package control

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/credential"
	"mcp-gateway/discovery"
	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/store"
)

// Register 是由服务主动上报的来源，其他的都由网关去找。
const Register = "register"

// Discovery 是服务发现的一个来源。
type Discovery struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	Kind          string     `json:"kind"`
	URL           string     `json:"url"`
	Namespaces    []string   `json:"namespaces"`
	CredentialID  *int64     `json:"credentialId"`
	OldUntil      *time.Time `json:"oldUntil"` // 换掉的旧令牌还能用到什么时候
	Owners        []string   `json:"owners"`
	TrustOwners   bool       `json:"trustOwners"`
	UseCredential *int64     `json:"useCredential"`
	Auto          bool       `json:"auto"`
	Grouped       bool       `json:"grouped"`
	EveryMinutes  int        `json:"everyMinutes"`
	CheckedAt     *time.Time `json:"checkedAt"` // 上次去找的时间，或上次有服务上报的时间
	Failures      int        `json:"failures"`
	Error         string     `json:"error"`
	Skipped       []string   `json:"skipped"`
	CreatedBy     string     `json:"createdBy"`
	CreatedAt     time.Time  `json:"createdAt"`
	Found         int        `json:"found"`
	New           int        `json:"new"`     // 待添加
	Missing       int        `json:"missing"` // 已添加，但来源里已经没有了
}

const discoveryColumns = `d.id, d.name, d.kind, d.url, d.namespaces, d.credential_id, case when d.old_until > now() then d.old_until end as old_until, d.owners, d.trust_owners, d.use_credential,
	d.auto, d.grouped, d.every_minutes, case when d.kind = 'register' then (select max(seen_at) from found f where f.discovery_id = d.id) else d.checked_at end as checked_at,
	d.failures, d.error, d.skipped, d.created_by, d.created_at,
	(select count(*) from found f where f.discovery_id = d.id) as found,
	(select count(*) from found f where f.discovery_id = d.id and f.state = 'new') as new,
	(select count(*) from found f where f.discovery_id = d.id and f.state = 'added' and f.missing_since is not null) as missing`

// Found 是找到的一个服务。
type Found struct {
	ID           int64             `json:"id"`
	DiscoveryID  int64             `json:"discoveryId"`
	Discovery    string            `json:"discovery"`
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	Protocol     string            `json:"protocol"`
	URL          string            `json:"url"`
	Options      map[string]string `json:"options"`
	Owners       []string          `json:"owners"` // 添加后由谁负责
	State        string            `json:"state"`  // new、added 或 ignored
	SourceID     *int64            `json:"sourceId"`
	Source       string            `json:"source"`
	Outdated     bool              `json:"outdated"` // 来源里的信息变了，已添加的服务还没更新
	Error        string            `json:"error"`
	MissingSince *time.Time        `json:"missingSince"`
	CreatedAt    time.Time         `json:"createdAt"`
}

// Discoveries 列出全部来源。
func (s *Service) Discoveries(ctx context.Context) ([]Discovery, error) {
	return store.All[Discovery](ctx, s.db, `select `+discoveryColumns+` from discoveries d order by d.name`)
}

// Found 列出找到的全部服务，待处理的在前。
func (s *Service) Found(ctx context.Context) ([]Found, error) {
	return store.All[Found](ctx, s.db, `select f.id, f.discovery_id, d.name as discovery, f.name, f.description, f.protocol, f.url, f.options,
		case when d.trust_owners and f.owners <> '{}' then f.owners else d.owners end as owners, f.state, f.source_id, coalesce(s.name, '') as source, f.outdated, f.error, f.missing_since, f.created_at
		from found f join discoveries d on d.id = f.discovery_id left join sources s on s.id = f.source_id
		order by f.state = 'new' desc, f.outdated desc, f.missing_since is null, f.name, f.id`)
}

func (s *Service) discovery(ctx context.Context, id int64) (*Discovery, error) {
	d, err := store.One[Discovery](ctx, s.db, `select `+discoveryColumns+` from discoveries d where d.id = $1`, id)
	if errors.Is(err, store.ErrNone) {
		return nil, store.Problemf(404, "该发现源不存在")
	}
	return &d, err
}

// DiscoveryInput 是添加或修改发现源时填写的内容。
type DiscoveryInput struct {
	ID                          int64
	Name, Kind, URL             string
	Namespaces, Owners          []string
	CredentialID, UseCredential *int64
	TrustOwners, Auto, Grouped  bool
	EveryMinutes                int
}

// SaveDiscovery 添加或修改一个发现源。需要去找的，先找一遍，找不了就不保存。token 是注册令牌，只有这一次能看到。
func (s *Service) SaveDiscovery(ctx context.Context, u *identity.User, in DiscoveryInput) (id int64, token string, err error) {
	if err := need(u, identity.Admin); err != nil {
		return 0, "", err
	}
	if in.ID != 0 {
		old, err := s.discovery(ctx, in.ID)
		if err != nil {
			return 0, "", err
		}
		in.Kind = old.Kind
	}
	in.Name, in.URL, in.Owners = strings.TrimSpace(in.Name), strings.TrimSpace(in.URL), identity.CleanOwners(in.Owners)
	in.Namespaces = slices.DeleteFunc(append([]string{}, in.Namespaces...), func(n string) bool { return strings.TrimSpace(n) == "" })
	switch {
	case in.Name == "":
		return 0, "", store.Problemf(400, "请填写名称")
	case in.Kind != Register && s.Finders[in.Kind] == nil:
		return 0, "", store.Problemf(400, "请选择发现源")
	case strings.HasPrefix(in.Kind, "catalog") && in.URL == "":
		return 0, "", store.Problemf(400, "请填写服务目录地址")
	case in.EveryMinutes < 1 || in.EveryMinutes > 60*24*7:
		return 0, "", store.Problemf(400, "间隔需在1分钟到7天之间")
	}
	personal, err := store.Value[bool](ctx, s.db, `select exists (select 1 from credentials where id in ($1, $2) and kind = 'user')`, in.CredentialID, in.UseCredential)
	if err != nil {
		return 0, "", err
	}
	if personal {
		return 0, "", store.Problemf(400, "服务发现不支持用户授权类型的凭证，请更换凭证")
	}
	var all []discovery.Entry
	var skipped []string
	if in.Kind != Register {
		if all, skipped, err = s.find(ctx, in.Kind, in.URL, in.Namespaces, in.CredentialID); err != nil {
			return 0, "", err
		}
	}
	err = s.db.Tx(ctx, func(tx pgx.Tx) (err error) {
		action := "修改发现源"
		if in.ID == 0 {
			action = "添加发现源"
			var secret []byte
			if in.Kind == Register {
				token = tokenPrefix + rand.Text()
				secret = digest(token)
			}
			in.ID, err = store.Value[int64](ctx, tx, `insert into discoveries (name, kind, url, namespaces, credential_id, secret, owners, trust_owners, use_credential, auto, grouped, every_minutes, created_by)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) returning id`,
				in.Name, in.Kind, in.URL, in.Namespaces, in.CredentialID, secret, in.Owners, in.TrustOwners, in.UseCredential, in.Auto, in.Grouped, in.EveryMinutes, u.Name)
		} else {
			_, err = tx.Exec(ctx, `update discoveries set name = $2, url = $3, namespaces = $4, credential_id = $5, owners = $6, trust_owners = $7, use_credential = $8, auto = $9, grouped = $10, every_minutes = $11 where id = $1`,
				in.ID, in.Name, in.URL, in.Namespaces, in.CredentialID, in.Owners, in.TrustOwners, in.UseCredential, in.Auto, in.Grouped, in.EveryMinutes)
		}
		if err != nil {
			return store.Explain(err, fmt.Sprintf("名称%q已被使用", in.Name), "该凭证不存在")
		}
		if in.Kind != Register {
			if err := s.merge(ctx, tx, in.ID, in.TrustOwners, all, skipped); err != nil {
				return err
			}
		}
		return store.Record(ctx, tx, u.Name, action, in.Name, map[string]any{"kind": in.Kind, "url": in.URL, "namespaces": in.Namespaces, "owners": in.Owners, "trustOwners": in.TrustOwners, "auto": in.Auto, "grouped": in.Grouped})
	})
	if err != nil {
		return 0, "", err
	}
	s.nudge()
	return in.ID, token, nil
}

// DeleteDiscovery 删掉一个来源。已经添加的服务不受影响。
func (s *Service) DeleteDiscovery(ctx context.Context, u *identity.User, id int64) error {
	if err := need(u, identity.Admin); err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		name, err := store.Value[string](ctx, tx, `delete from discoveries where id = $1 returning name`, id)
		if errors.Is(err, store.ErrNone) {
			return store.Problemf(404, "该发现源不存在")
		} else if err != nil {
			return err
		}
		return store.Record(ctx, tx, u.Name, "删除发现源", name, nil)
	})
}

const tokenPrefix = "mgr_" // 注册令牌

func digest(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// RotateToken 换一个注册令牌。旧的再留一天，让各个服务有时间换上新的。
func (s *Service) RotateToken(ctx context.Context, u *identity.User, id int64) (string, error) {
	if err := need(u, identity.Admin); err != nil {
		return "", err
	}
	token := tokenPrefix + rand.Text()
	return token, s.db.Tx(ctx, func(tx pgx.Tx) error {
		name, err := store.Value[string](ctx, tx, `update discoveries set old_secret = secret, old_until = now() + interval '1 day', secret = $2 where id = $1 and kind = 'register' returning name`, id, digest(token))
		if errors.Is(err, store.ErrNone) {
			return store.Problemf(404, "该发现源不存在，或未使用注册令牌")
		} else if err != nil {
			return err
		}
		return store.Record(ctx, tx, u.Name, "轮换注册令牌", name, nil)
	})
}

const maxFound = 10000

// find 去来源里找一遍，不存任何东西。
func (s *Service) find(ctx context.Context, kind, addr string, namespaces []string, cred *int64) ([]discovery.Entry, []string, error) {
	c, err := s.creds.ForImport(ctx, cred, credential.HostOf(addr), nil)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	all, skipped, err := s.Finders[kind].Find(ctx, discovery.Query{URL: addr, Namespaces: namespaces, Credential: c})
	if err != nil {
		return nil, nil, store.Problemf(422, "获取服务列表失败：%s", gateway.Reason(err))
	}
	if len(all) > maxFound {
		return nil, nil, store.Problemf(422, "服务数量超过%d个，请缩小范围", maxFound)
	}
	kept, seen := []discovery.Entry{}, map[string]bool{}
	for _, e := range all {
		if err := s.accept(&e); err != nil {
			skipped = append(skipped, cmp.Or(e.Name, e.URL, "未命名的服务")+"："+err.Error())
			continue
		}
		if seen[e.Key] {
			skipped = append(skipped, e.Name+"：与其他服务重复")
			continue
		}
		seen[e.Key] = true
		kept = append(kept, e)
	}
	return kept, skipped, nil
}

// accept 清理一个服务的信息，并确认网关接得了。
func (s *Service) accept(e *discovery.Entry) error {
	if err := discovery.Tidy(e); err != nil {
		return err
	}
	if s.Protocols[e.Protocol] == nil {
		return fmt.Errorf("暂不支持协议类型%q", e.Protocol)
	}
	return nil
}

// revised 报告来源里的信息有没有变，变了的话已添加的服务也要跟着改。$3 是要不要看负责人。
const revised = `((found.protocol, found.url, found.options) is distinct from (excluded.protocol, excluded.url, excluded.options) or $3 and found.owners is distinct from excluded.owners)`

// note 记下找到的服务，已有的就更新。
func (s *Service) note(ctx context.Context, tx pgx.Tx, id int64, trust bool, all []discovery.Entry) error {
	_, err := tx.Exec(ctx, `insert into found (discovery_id, key, name, description, protocol, url, options, owners)
		select $1, key, name, description, protocol, url, options, array(select jsonb_array_elements_text(owners))
		from jsonb_to_recordset($2) as e(key text, name text, description text, protocol text, url text, options jsonb, owners jsonb)
		on conflict (discovery_id, key) do update set name = excluded.name, description = excluded.description, protocol = excluded.protocol, url = excluded.url, options = excluded.options, owners = excluded.owners,
			seen_at = now(), missing_since = null, outdated = found.outdated or found.state = 'added' and `+revised+`,
			failures = case when `+revised+` then 0 else found.failures end, error = case when `+revised+` then '' else found.error end, retry_at = case when `+revised+` then now() else found.retry_at end`, id, list(all), trust)
	if err != nil {
		return err
	}
	// 手工添加过的，直接对上，不用再添加一遍。
	_, err = tx.Exec(ctx, `update found f set state = 'added', source_id = s.id, error = '' from sources s where f.discovery_id = $1 and f.state = 'new' and s.protocol = f.protocol and s.url = f.url`, id)
	return err
}

// merge 用找到的全部服务更新列表。没找到的不会删掉已添加的服务，只做标记，由人决定。
func (s *Service) merge(ctx context.Context, tx pgx.Tx, id int64, trust bool, all []discovery.Entry, skipped []string) error {
	if _, err := tx.Exec(ctx, `select 1 from discoveries where id = $1 for update`, id); err != nil { // 两边同时在找，排个队
		return err
	}
	if err := s.note(ctx, tx, id, trust, all); err != nil {
		return err
	}
	keys := []string{}
	for _, e := range all {
		keys = append(keys, e.Key)
	}
	if _, err := tx.Exec(ctx, `delete from found where discovery_id = $1 and state = 'new' and key <> all($2)`, id, keys); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update found set missing_since = now() where discovery_id = $1 and missing_since is null and key <> all($2)`, id, keys); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update discoveries set checked_at = now(), failures = 0, error = '', skipped = $2, next_check_at = now() + make_interval(mins => every_minutes) where id = $1`, id, list(skipped))
	return err
}

// expire 标出很久没上报的服务。还没添加的就不用留着了。
func (s *Service) expire(ctx context.Context, d *Discovery) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from found where discovery_id = $1 and state = 'new' and seen_at < now() - make_interval(mins => $2)`, d.ID, d.EveryMinutes); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update found set missing_since = seen_at where discovery_id = $1 and missing_since is null and seen_at < now() - make_interval(mins => $2)`, d.ID, d.EveryMinutes); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update discoveries set next_check_at = now() + interval '1 minute' where id = $1`, d.ID)
		return err
	})
}

// CheckDiscovery 马上去找一遍，返回更新后的情况。
func (s *Service) CheckDiscovery(ctx context.Context, u *identity.User, id int64) (*Discovery, error) {
	if err := need(u, identity.Admin); err != nil {
		return nil, err
	}
	if err := s.scan(ctx, id); err != nil {
		return nil, err
	}
	s.nudge()
	return s.discovery(ctx, id)
}

func (s *Service) scan(ctx context.Context, id int64) error {
	d, err := s.discovery(ctx, id)
	if err != nil {
		return err
	}
	if d.Kind == Register {
		return s.expire(ctx, d)
	}
	if s.Finders[d.Kind] == nil {
		return store.Problemf(400, "请选择发现源")
	}
	all, skipped, err := s.find(ctx, d.Kind, d.URL, d.Namespaces, d.CredentialID)
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		_, dbErr := s.db.Exec(ctx, `update discoveries set failures = failures + 1, error = $2, checked_at = now(),
			next_check_at = now() + make_interval(mins => least(5 * (1 << least(failures, 10)), greatest(every_minutes, 5))) where id = $1`, id, err.Error())
		return errors.Join(err, dbErr)
	}
	return s.db.Tx(ctx, func(tx pgx.Tx) error { return s.merge(ctx, tx, id, d.TrustOwners, all, skipped) })
}

// candidate 是准备添加的服务，以及管理员给这个来源定下的规矩。
type candidate struct {
	ID                       int64
	Key, Name, Protocol, URL string
	Options                  map[string]string
	Owners                   []string
	SourceID, UseCredential  *int64
	Grouped                  bool
	Trusted                  bool // 负责人是来源里写明的
}

func (s *Service) candidate(ctx context.Context, db store.DB, id int64) (*candidate, error) {
	c, err := store.One[candidate](ctx, db, `select f.id, f.key, f.name, f.protocol, f.url, f.options, case when d.trust_owners and f.owners <> '{}' then f.owners else d.owners end as owners,
		f.source_id, d.use_credential, d.grouped, d.trust_owners and f.owners <> '{}' as trusted from found f join discoveries d on d.id = f.discovery_id where f.id = $1`, id)
	if errors.Is(err, store.ErrNone) {
		return nil, store.Problemf(404, "该服务已不在列表中，请刷新后重试")
	}
	c.Owners = identity.CleanOwners(c.Owners)
	return &c, err
}

// adopt 添加一个找到的服务，或让已添加的服务跟上发现源里的变更。
func (s *Service) adopt(ctx context.Context, u *identity.User, id int64) error {
	c, err := s.candidate(ctx, s.db, id)
	if err != nil {
		return err
	}
	if err := canEdit(u, c.Owners); err != nil {
		return err
	}
	in := SourceInput{FoundID: &c.ID, Name: c.Name, Protocol: c.Protocol, URL: c.URL, Options: c.Options, CredentialID: c.UseCredential, Owners: c.Owners, EveryMinutes: 60, found: c}
	if c.SourceID != nil {
		old, err := s.source(ctx, s.db, *c.SourceID)
		if err != nil {
			return err
		}
		in.ID, in.Name, in.CredentialID, in.ImportUser, in.EveryMinutes = old.ID, old.Name, old.CredentialID, old.ImportUser, old.EveryMinutes
		if !c.Trusted {
			in.Owners = old.Owners
		}
		in.Options = maps.Clone(old.Options)
		maps.Copy(in.Options, c.Options)
	} else {
		taken, err := store.Value[bool](ctx, s.db, `select exists (select 1 from sources where name = $1)`, in.Name)
		if err != nil {
			return err
		}
		if taken { // 编号更完整，例如 Kubernetes 里的 命名空间/名称
			in.Name = c.Key
		}
	}
	_, err = s.SaveSource(ctx, u, in)
	if base := baseFor(err, c.URL); base != "" {
		in.Options = maps.Clone(c.Options)
		in.Options["baseURL"] = base
		_, err = s.SaveSource(ctx, u, in)
	}
	return err
}

// baseFor 在来源没写明接口地址时，看能不能放心地用接口定义里写的。
// 和文档在同一台主机上才行。不然文档被人改了，请求和凭证就会发到别处去。
func baseFor(err error, doc string) string {
	var p *store.Problem
	if !errors.As(err, &p) {
		return ""
	}
	data, _ := p.Data.(map[string]any)
	from, err := url.Parse(doc)
	if data["option"] != "baseURL" || err != nil || from.Host == "" {
		return ""
	}
	suggest, _ := data["suggest"].([]string)
	if len(suggest) == 0 {
		return from.Scheme + "://" + from.Host
	}
	for _, addr := range suggest {
		if to, err := url.Parse(addr); err == nil && to.Host == from.Host && to.Scheme == from.Scheme {
			return addr
		}
	}
	return ""
}

// failed 记下没能添加的原因，过一阵重试。返回给人看的说明。
func (s *Service) failed(ctx context.Context, id int64, err error) string {
	reason := "网关内部错误，请稍后重试"
	if p := (*store.Problem)(nil); errors.As(err, &p) {
		reason = p.Text
	} else {
		slog.Error("添加发现的服务失败", "id", id, "err", err)
	}
	if _, err := s.db.Exec(ctx, `update found set failures = failures + 1, error = $2, retry_at = now() + make_interval(mins => least(5 * (1 << least(failures, 10)), 1440)) where id = $1`, id, reason); err != nil && ctx.Err() == nil {
		slog.Error("记录添加结果失败", "id", id, "err", err)
	}
	return reason
}

// FoundFailure 是没能处理的一个服务和原因。
type FoundFailure struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Error string `json:"error"`
}

// HandleFound 处理找到的服务：添加（add）、忽略（ignore）或恢复（restore）。有的不行，不影响其他的。
func (s *Service) HandleFound(ctx context.Context, u *identity.User, ids []int64, action string) ([]FoundFailure, error) {
	if len(ids) == 0 || len(ids) > 100 {
		return nil, store.Problemf(400, "每次可处理1到100个服务")
	}
	failed := []FoundFailure{}
	var mu sync.Mutex
	fail := func(id int64, name, reason string) {
		mu.Lock()
		defer mu.Unlock()
		failed = append(failed, FoundFailure{id, name, reason})
	}
	switch action {
	case "add":
		queue := make(chan int64, len(ids))
		for _, id := range ids {
			queue <- id
		}
		close(queue)
		var wg sync.WaitGroup
		for range min(workers, len(ids)) {
			wg.Go(func() {
				for id := range queue {
					err := s.adopt(ctx, u, id)
					if err == nil || ctx.Err() != nil {
						continue
					}
					var p *store.Problem
					if errors.As(err, &p) && (p.Status == 403 || p.Status == 404) { // 和服务本身无关，不用记
						fail(id, "", p.Text)
						continue
					}
					name, _ := store.Value[string](ctx, s.db, `select name from found where id = $1`, id)
					fail(id, name, s.failed(ctx, id, err))
				}
			})
		}
		wg.Wait()
		return failed, ctx.Err()
	case "ignore", "restore":
		return failed, s.db.Tx(ctx, func(tx pgx.Tx) error {
			for _, id := range ids {
				c, err := s.candidate(ctx, tx, id)
				if err == nil {
					err = canEdit(u, c.Owners)
				}
				if p := (*store.Problem)(nil); errors.As(err, &p) {
					fail(id, "", p.Text)
					continue
				} else if err != nil {
					return err
				}
				// 已添加的只是不跟着改，服务本身不受影响。
				change, verb := `state = case when state = 'added' then state else 'ignored' end, outdated = false`, "忽略发现的服务"
				if action == "restore" {
					change, verb = `state = case when state = 'ignored' then 'new' else state end, failures = 0, retry_at = now()`, "恢复发现的服务"
				}
				if _, err := tx.Exec(ctx, `update found set `+change+`, error = '' where id = $1`, id); err != nil {
					return err
				}
				if err := store.Record(ctx, tx, u.Name, verb, c.Name, nil); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return nil, store.Problemf(400, "操作无效")
}

// Reported 是对一次上报的回答。
type Reported struct {
	State string `json:"state"` // new：待添加；added：已添加；ignored：已忽略
	Every int    `json:"every"` // 建议多少秒后再上报
}

// Report 处理一个服务的上报。同一个服务的多个副本都可以上报，以最后一次为准。
func (s *Service) Report(ctx context.Context, token string, e discovery.Entry) (*Reported, error) {
	d, err := store.One[struct {
		ID           int64
		TrustOwners  bool
		Auto         bool
		EveryMinutes int
		Full         bool
	}](ctx, s.db, `select id, trust_owners, auto, every_minutes, (select count(*) from found where discovery_id = d.id) >= $2 as full from discoveries d
		where kind = 'register' and (secret = $1 or old_secret = $1 and old_until > now())`, digest(token), maxFound)
	if errors.Is(err, store.ErrNone) {
		return nil, store.Problemf(401, "注册令牌无效")
	} else if err != nil {
		return nil, err
	}
	if d.Full {
		return nil, store.Problemf(409, "注册的服务过多，请联系管理员")
	}
	e.Key = "" // 只认名称。一个服务换了地址，还是同一个服务
	if err := s.accept(&e); err != nil {
		return nil, store.Problemf(400, "%s", err.Error())
	}
	if strings.HasSuffix(e.Protocol, "-ext") {
		return nil, store.Problemf(400, "仅支持注册内部服务")
	}
	out := &Reported{Every: max(20, d.EveryMinutes*60/3)} // 偶尔漏一次，不至于当成消失
	err = s.db.Tx(ctx, func(tx pgx.Tx) error {
		if err := s.note(ctx, tx, d.ID, d.TrustOwners, []discovery.Entry{e}); err != nil {
			return err
		}
		out.State, err = store.Value[string](ctx, tx, `select state from found where discovery_id = $1 and key = $2`, d.ID, e.Key)
		return err
	})
	if err != nil {
		return nil, err
	}
	if d.Auto && out.State == "new" {
		s.nudge()
	}
	return out, nil
}

// system 是定时任务。它做的事都是管理员事先定好的。
var system = &identity.User{Name: "系统", Roles: []string{identity.Admin}}

// workers 是同时处理多少个服务。有的服务很慢，不能让它挡住其他的。
const workers = 8

// scanOne 去一个到期的来源里找。没有到期的就返回假。
func (s *Service) scanOne(ctx context.Context) bool {
	due, err := store.One[struct {
		ID   int64
		Name string
	}](ctx, s.db, `update discoveries set next_check_at = now() + interval '5 minutes' where id =
		(select id from discoveries where next_check_at <= now() order by next_check_at limit 1 for update skip locked) returning id, name`)
	if err != nil {
		if !errors.Is(err, store.ErrNone) && ctx.Err() == nil {
			slog.Error("查询发现源失败", "err", err)
		}
		return false
	}
	if err := s.scan(ctx, due.ID); err != nil && ctx.Err() == nil {
		slog.Warn("服务发现失败，已添加的上游服务不受影响", "discovery", due.Name, "err", err)
	}
	return ctx.Err() == nil
}

// adoptOne 在自动添加的来源里，添加或更新一个服务。
func (s *Service) adoptOne(ctx context.Context) bool {
	due, err := store.One[struct {
		ID   int64
		Name string
	}](ctx, s.db, `update found set retry_at = now() + interval '10 minutes' where id =
		(select f.id from found f join discoveries d on d.id = f.discovery_id where d.auto and f.missing_since is null and (f.state = 'new' or f.state = 'added' and f.outdated) and f.retry_at <= now()
		order by f.retry_at, f.id limit 1 for update of f skip locked) returning id, name`)
	if err != nil {
		if !errors.Is(err, store.ErrNone) && ctx.Err() == nil {
			slog.Error("查询待添加的服务失败", "err", err)
		}
		return false
	}
	switch err := s.adopt(ctx, system, due.ID); {
	case ctx.Err() != nil:
		return false
	case err != nil:
		slog.Warn("自动添加服务失败", "service", due.Name, "reason", s.failed(ctx, due.ID, err))
	default:
		slog.Info("已自动添加服务", "service", due.Name)
	}
	return true
}

// nudge 让定时任务马上跑一轮，不用等到下次。
func (s *Service) nudge() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// drain 用几个协程一起做，直到没有可做的。
func drain(ctx context.Context, one func(context.Context) bool) {
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for one(ctx) {
			}
		})
	}
	wg.Wait()
}
