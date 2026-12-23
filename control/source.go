package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/credential"
	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/store"
)

// Source 是接进来的一个服务：一份 OpenAPI 文档、一个 gRPC 服务，或一个第三方 MCP server。
type Source struct {
	ID           int64             `json:"id"`
	Name         string            `json:"name"`
	Protocol     string            `json:"protocol"`
	URL          string            `json:"url"`
	HasDocument  bool              `json:"hasDocument"`
	Options      map[string]string `json:"options"`
	CredentialID *int64            `json:"credentialId"`
	ImportUser   *int64            `json:"importUser"`
	Owners       []string          `json:"owners"`
	EveryMinutes int               `json:"everyMinutes"`
	NextCheckAt  *time.Time        `json:"nextCheckAt"`
	CheckedAt    *time.Time        `json:"checkedAt"`
	ChangedAt    *time.Time        `json:"changedAt"`
	Failures     int               `json:"failures"`
	Error        string            `json:"error"`
	Skipped      []string          `json:"skipped"`
	Auth         []string          `json:"auth"`
	CreatedBy    string            `json:"createdBy"`
	CreatedAt    time.Time         `json:"createdAt"`
	Tools        int               `json:"tools"`
	Pending      int               `json:"pending"`
	FoundIn      string            `json:"foundIn"`      // 由哪个来源服务发现。空表示手工添加
	MissingSince *time.Time        `json:"missingSince"` // 从什么时候起，来源里没有它了
}

const sourceColumns = `s.id, s.name, s.protocol, s.url, s.document is not null as has_document, s.options, s.credential_id, s.import_user, s.owners,
	s.every_minutes, s.next_check_at, s.checked_at, s.changed_at, s.failures, s.error, s.skipped, s.auth, s.created_by, s.created_at,
	(select count(*) from tools t where t.source_id = s.id and t.removed_at is null) as tools,
	(select count(*) from tools t join revisions r on r.tool_id = t.id where t.source_id = s.id and t.removed_at is null and r.status = 'pending') as pending,
	coalesce((select d.name from found f join discoveries d on d.id = f.discovery_id where f.source_id = s.id order by f.missing_since is not null, f.id limit 1), '') as found_in,
	(select case when bool_and(f.missing_since is not null) then max(f.missing_since) end from found f where f.source_id = s.id) as missing_since`

// Sources 列出全部服务。
func (s *Service) Sources(ctx context.Context) ([]Source, error) {
	return store.All[Source](ctx, s.db, `select `+sourceColumns+` from sources s order by s.name`)
}

func (s *Service) source(ctx context.Context, db store.DB, id int64) (*Source, error) {
	src, err := store.One[Source](ctx, db, `select `+sourceColumns+` from sources s where s.id = $1`, id)
	if errors.Is(err, store.ErrNone) {
		return nil, store.Problemf(404, "该上游服务不存在")
	}
	return &src, err
}

// SourceInput 是新建或修改服务时填的内容。
type SourceInput struct {
	ID           int64             `json:"id"`
	Name         string            `json:"name"`
	Protocol     string            `json:"protocol"`
	URL          string            `json:"url"`
	Document     *[]byte           `json:"document"` // 直接给出的接口定义，JSON 里是 base64。不传表示不改
	Options      map[string]string `json:"options"`
	CredentialID *int64            `json:"credentialId"`
	ImportUser   *int64            `json:"importUser"`
	Owners       []string          `json:"owners"`
	EveryMinutes int               `json:"everyMinutes"`
	FoundID      *int64            `json:"foundId"` // 添加的是服务发现找到的哪个服务

	document []byte
	found    *candidate // 按来源里定好的规矩添加，负责人不用管理员再指定一遍
}

func (in *SourceInput) clean() error {
	in.Name, in.URL = strings.TrimSpace(in.Name), strings.TrimSpace(in.URL)
	if in.EveryMinutes < 0 || in.EveryMinutes > 60*24*30 {
		return store.Problemf(400, "同步间隔需在0到30天之间，0表示不自动同步")
	}
	if in.Document != nil {
		if in.document = *in.Document; len(in.document) == 0 {
			in.document = nil
		}
	}
	if in.URL == "" && in.document == nil {
		return store.Problemf(400, "请填写地址，或上传接口定义")
	}
	if in.Options == nil {
		in.Options = map[string]string{}
	}
	maps.DeleteFunc(in.Options, func(_, v string) bool { return strings.TrimSpace(v) == "" })
	in.Owners = identity.CleanOwners(in.Owners)
	return nil
}

const unread = "获取接口定义失败："

// read 按填的内容去读接口定义，不存任何东西。
func (s *Service) read(ctx context.Context, in *SourceInput) (gateway.Catalog, error) {
	if s.Protocols[in.Protocol] == nil {
		return gateway.Catalog{}, store.Problemf(400, "暂不支持协议类型%q", in.Protocol)
	}
	cred, err := s.creds.ForImport(ctx, in.CredentialID, credential.HostOf(in.URL), in.ImportUser)
	if err != nil {
		return gateway.Catalog{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	c, err := gateway.Import(ctx, s.Protocols, gateway.Source{Protocol: in.Protocol, URL: in.URL, Document: in.document, Options: in.Options, Credential: cred})
	var missing *gateway.NeedsOption
	switch {
	case errors.As(err, &missing):
		return c, &store.Problem{Status: 422, Text: missing.Error(), Data: map[string]any{"option": missing.Name, "suggest": list(missing.Suggest)}}
	case errors.Is(err, gateway.ErrUnauthorized) && len(cred.Header)+len(cred.Query) == 0:
		return c, store.Problemf(422, unread+"该服务需要认证，请选择目标主机包含 %s 的凭证", credential.HostOf(in.URL))
	case errors.Is(err, gateway.ErrUnauthorized):
		return c, store.Problemf(422, unread+"凭证无效，请检查凭证")
	case err != nil:
		return c, store.Problemf(422, unread+"%s", gateway.Reason(err))
	case len(c.Tools) == 0: // 多半是地址不对，或对方出了问题。不能当成“全部接口都删了”
		return c, &store.Problem{Status: 422, Text: "接口定义中没有可用的接口", Data: map[string]any{"skipped": list(c.Skipped)}}
	}
	return c, nil
}

// PreviewTool 是预览时给人看的工具。
type PreviewTool struct {
	Key         string          `json:"key"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Fields      []string        `json:"fields"`
	Write       bool            `json:"write"`
	Host        string          `json:"host"`
}

// Preview 是预览的结果。
type Preview struct {
	Tools   []PreviewTool `json:"tools"`
	Skipped []string      `json:"skipped"`
	Auth    []string      `json:"auth"`
}

// Preview 预览一个服务，看看能变出哪些工具。不存任何东西。
func (s *Service) Preview(ctx context.Context, u *identity.User, in SourceInput) (*Preview, error) {
	if err := need(u, identity.Editor); err != nil {
		return nil, err
	}
	if err := in.clean(); err != nil {
		return nil, err
	}
	c, err := s.read(ctx, &in)
	if err != nil {
		return nil, err
	}
	p := &Preview{Tools: []PreviewTool{}, Skipped: list(c.Skipped), Auth: list(c.Auth)}
	for _, t := range c.Tools {
		p.Tools = append(p.Tools, PreviewTool{t.Key, t.Name, t.Description, t.InputSchema, list(t.Fields), t.Write, t.Host})
	}
	return p, nil
}

// SaveSource 新建或修改一个服务。影响导入结果的内容变了，就马上重新读一遍，读不到就不保存。
func (s *Service) SaveSource(ctx context.Context, u *identity.User, in SourceInput) (int64, error) {
	if err := in.clean(); err != nil {
		return 0, err
	}
	if in.Name == "" {
		return 0, store.Problemf(400, "请填写名称")
	}
	if in.FoundID != nil && in.found == nil { // 在表单里改过才提交的
		c, err := s.candidate(ctx, s.db, *in.FoundID)
		if err != nil {
			return 0, err
		}
		if in.ID != 0 || c.SourceID != nil {
			return 0, store.Problemf(409, "该上游服务已添加")
		}
		if in.found = c; !u.Is() {
			in.Owners = c.Owners
		}
	}
	var old *Source
	reread := true
	if in.ID != 0 {
		var err error
		if old, err = s.source(ctx, s.db, in.ID); err != nil {
			return 0, err
		}
		if err := canEdit(u, old.Owners); err != nil {
			return 0, err
		}
		if in.Document == nil {
			if in.document, err = store.Value[[]byte](ctx, s.db, `select document from sources where id = $1`, in.ID); err != nil {
				return 0, err
			}
		}
		if in.Protocol != old.Protocol {
			return 0, store.Problemf(400, "协议类型不可修改，请重新添加上游服务")
		}
		reread = in.Document != nil || in.URL != old.URL || !maps.Equal(in.Options, old.Options) || !same(in.CredentialID, old.CredentialID) || !same(in.ImportUser, old.ImportUser)
	} else if in.found != nil {
		if err := canEdit(u, in.found.Owners); err != nil {
			return 0, err
		}
	} else if err := need(u, identity.Editor); err != nil {
		return 0, err
	}
	if !u.Is() && in.found == nil { // 负责人能审核工具，所以只有管理员能指定
		if in.Owners = []string{}; old != nil {
			in.Owners = old.Owners
		}
	}
	if !u.Is() && in.ImportUser != nil && *in.ImportUser != u.ID && (old == nil || !same(in.ImportUser, old.ImportUser)) {
		return 0, store.Problemf(403, "获取接口定义时，仅可使用你自己的授权")
	}
	var c gateway.Catalog
	if reread {
		var err error
		if c, err = s.read(ctx, &in); err != nil {
			return 0, err
		}
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) (err error) {
		action := "修改上游服务"
		if old == nil {
			action = "添加上游服务"
			in.ID, err = store.Value[int64](ctx, tx, `insert into sources (name, protocol, url, document, options, credential_id, import_user, owners, every_minutes, created_by)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) returning id`, in.Name, in.Protocol, in.URL, in.document, in.Options, in.CredentialID, in.ImportUser, in.Owners, in.EveryMinutes, u.Name)
		} else {
			_, err = tx.Exec(ctx, `update sources set name = $2, url = $3, document = $4, options = $5, credential_id = $6, import_user = $7, owners = $8, every_minutes = $9,
				next_check_at = case when $9 = 0 then null else least(next_check_at, now() + make_interval(mins => $9)) end where id = $1`,
				in.ID, in.Name, in.URL, in.document, in.Options, in.CredentialID, in.ImportUser, in.Owners, in.EveryMinutes)
		}
		if err != nil {
			return store.Explain(err, fmt.Sprintf("名称%q已被使用", in.Name), "该凭证不存在")
		}
		if reread {
			if _, err := s.apply(ctx, tx, in.ID, u.Name, c); err != nil {
				return err
			}
		}
		if old == nil { // 别的来源里也有它的话，一起对上
			if _, err := tx.Exec(ctx, `update found set state = 'added', source_id = $1, error = '' where state = 'new' and protocol = $2 and url = $3`, in.ID, in.Protocol, in.URL); err != nil {
				return err
			}
		}
		if in.found != nil {
			if _, err := tx.Exec(ctx, `update found set state = 'added', source_id = $2, outdated = false, failures = 0, error = '' where id = $1`, in.found.ID, in.ID); err != nil {
				return err
			}
			if old == nil && in.found.Grouped {
				if err := s.openGroup(ctx, tx, u.Name, in); err != nil {
					return err
				}
			}
		}
		cred, err := store.Value[*string](ctx, tx, `select (select name from credentials where id = $1)`, in.CredentialID)
		if err != nil {
			return err
		}
		if err := store.Record(ctx, tx, u.Name, action, in.Name, map[string]any{"protocol": in.Protocol, "url": in.URL, "options": in.Options, "credential": cred, "owners": in.Owners, "everyMinutes": in.EveryMinutes}); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.ConfigChanged) // 服务用哪份凭证，是立即生效的
	})
	return in.ID, err
}

func same[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// DeleteSource 删掉一个服务和它的全部工具。线上还在用的话不能删。
func (s *Service) DeleteSource(ctx context.Context, u *identity.User, id int64) error {
	src, err := s.source(ctx, s.db, id)
	if err != nil {
		return err
	}
	if err := need(u, identity.Editor); err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(7203453)`); err != nil { // 检查完、删掉之前，不能让别人又把它的工具发布出去
			return err
		}
		used, err := store.One[struct{ Slug, Tool string }](ctx, tx, `select s.slug, t->>'name' as tool from servers s join versions v on v.id = s.live_id,
			json_array_elements(v.content->'tools') t where t->>'source' = $1 limit 1`, fmt.Sprint(id))
		if err == nil {
			return store.Problemf(409, "无法删除，MCP Server %q 正在使用该上游服务的工具%q。请先移除工具并发布", used.Slug, used.Tool)
		} else if !errors.Is(err, store.ErrNone) {
			return err
		}
		if _, err := tx.Exec(ctx, `update tools set live_id = null where source_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update found set state = 'ignored', outdated = false where source_id = $1`, id); err != nil { // 是人删掉的，不能过一会儿又自己加回来
			return err
		}
		if _, err := tx.Exec(ctx, `delete from sources where id = $1`, id); err != nil {
			return err
		}
		if err := store.Record(ctx, tx, u.Name, "删除上游服务", src.Name, nil); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.ConfigChanged)
	})
}

// CheckSource 马上重新读一遍接口定义，返回有几处变化。
func (s *Service) CheckSource(ctx context.Context, u *identity.User, id int64) (int, error) {
	src, err := s.source(ctx, s.db, id)
	if err != nil {
		return 0, err
	}
	if err := canEdit(u, src.Owners); err != nil {
		return 0, err
	}
	return s.check(ctx, id, u.Name)
}

// check 重新读一遍并记下结果。读不到时只记错误，已经通过的工具不受影响。
func (s *Service) check(ctx context.Context, id int64, actor string) (int, error) {
	in, err := store.One[struct {
		Protocol, URL            string
		Document                 []byte
		Options                  map[string]string
		CredentialID, ImportUser *int64
	}](ctx, s.db, `select protocol, url, document, options, credential_id, import_user from sources where id = $1`, id)
	if err != nil {
		return 0, err
	}
	c, err := s.read(ctx, &SourceInput{Protocol: in.Protocol, URL: in.URL, document: in.Document, Options: in.Options, CredentialID: in.CredentialID, ImportUser: in.ImportUser})
	if err != nil {
		if ctx.Err() != nil {
			return 0, err
		}
		// 失败后先 5 分钟重试，再逐渐拉长，最长不超过平时的间隔。
		_, dbErr := s.db.Exec(ctx, `update sources set failures = failures + 1, error = $2, checked_at = now(),
			next_check_at = case when every_minutes = 0 then null else now() + make_interval(mins => least(5 * (1 << least(failures, 10)), greatest(every_minutes, 5))) end where id = $1`, id, strings.TrimPrefix(err.Error(), unread)) // 界面上已经写了读取失败，不用再说一遍
		return 0, errors.Join(err, dbErr)
	}
	var changes int
	err = s.db.Tx(ctx, func(tx pgx.Tx) error {
		changes, err = s.apply(ctx, tx, id, actor, c)
		return err
	})
	return changes, err
}

// existing 是库里已有的工具，以及它最近的版本。
type existing struct {
	ID        int64
	Key, Name string
	LiveID    *int64
	Removed   bool
}

// apply 把读到的工具和库里的比较，有变化的变成待审核的版本。
func (s *Service) apply(ctx context.Context, tx pgx.Tx, source int64, actor string, c gateway.Catalog) (changes int, err error) {
	if _, err := tx.Exec(ctx, `select 1 from sources where id = $1 for update`, source); err != nil { // 两边同时在读，排个队
		return 0, err
	}
	rows, err := store.All[existing](ctx, tx, `select id, key, name, live_id, removed_at is not null as removed from tools where source_id = $1`, source)
	if err != nil {
		return 0, err
	}
	byKey, names := map[string]existing{}, map[string]bool{}
	for _, t := range rows {
		byKey[t.Key], names[t.Name] = t, true
	}
	others, err := s.otherTools(ctx, tx, source)
	if err != nil {
		return 0, err
	}
	seen, fresh := map[string]bool{}, []int64{}
	for _, t := range c.Tools {
		if seen[t.Key] {
			c.Skipped = append(c.Skipped, t.Key+"：与其他接口重复")
			continue
		}
		seen[t.Key] = true
		old, ok := byKey[t.Key]
		if !ok {
			old = existing{Key: t.Key, Name: freeName(t.Name, names)}
			names[old.Name] = true
			if old.ID, err = store.Value[int64](ctx, tx, `insert into tools (source_id, key, name) values ($1, $2, $3) returning id`, source, old.Key, old.Name); err != nil {
				return 0, err
			}
			fresh = append(fresh, old.ID)
		}
		changed, err := s.revise(ctx, tx, old, t, actor, others)
		if err != nil {
			return 0, err
		}
		if changed || old.Removed {
			changes++
		}
		if old.Removed {
			if _, err := tx.Exec(ctx, `update tools set removed_at = null where id = $1`, old.ID); err != nil {
				return 0, err
			}
		}
	}
	for _, t := range rows {
		if seen[t.Key] || t.Removed {
			continue
		}
		changes++
		if _, err := tx.Exec(ctx, `update tools set removed_at = now() where id = $1`, t.ID); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `update revisions set status = 'superseded' where tool_id = $1 and status = 'pending'`, t.ID); err != nil {
			return 0, err
		}
	}
	if err := follow(ctx, tx, source, fresh); err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `update sources set failures = 0, error = '', skipped = $2, auth = $3, checked_at = now(), changed_at = case when $4 then now() else changed_at end,
		next_check_at = case when every_minutes = 0 then null else now() + make_interval(mins => every_minutes) end where id = $1`, source, list(c.Skipped), list(c.Auth), changes > 0)
	return changes, err
}

// revise 比较一个工具，变了就建一个待审核的版本。人工改过的说明和读写标记会带过去。
func (s *Service) revise(ctx context.Context, tx pgx.Tx, old existing, t gateway.Tool, actor string, others map[string]bool) (bool, error) {
	hash := fingerprint(t)
	past, err := store.All[Revision](ctx, tx, `select `+revisionColumns+` from revisions r where r.tool_id = $1 and (r.status = 'pending' or r.id = $2 or r.id = (select max(id) from revisions where tool_id = $1)) order by r.id desc`, old.ID, old.LiveID)
	if err != nil {
		return false, err
	}
	var live, pending, latest *Revision
	for i := range past {
		r := &past[i]
		if latest == nil {
			latest = r
		}
		if r.Status == "pending" {
			pending = r
		}
		if old.LiveID != nil && r.ID == *old.LiveID {
			live = r
		}
	}
	if pending != nil {
		latest = pending
	}
	if latest != nil && bytes.Equal(latest.Upstream, hash) { // 没变。被拒绝过的也不再拿出来烦人
		return false, nil
	}
	if pending != nil {
		if _, err := tx.Exec(ctx, `update revisions set status = 'superseded' where id = $1`, pending.ID); err != nil {
			return false, err
		}
	}
	if live != nil && bytes.Equal(live.Upstream, hash) { // 改了又改回去，线上那份就是对的
		return true, nil
	}
	next := Revision{Origin: "import", SourceText: text(t.Description), WriteGuess: t.Write, Write: t.Write}
	next.Description = next.SourceText
	if latest != nil {
		if latest.Description != latest.SourceText && latest.Description != "" {
			next.Description = latest.Description
		}
		if latest.WriteGuess == t.Write { // 猜的没变，人的判断就还算数
			next.Write = latest.Write
		}
	}
	_, err = store.Value[int64](ctx, tx, `insert into revisions (tool_id, upstream, origin, source_text, description, input_schema, fields, write_guess, write, host, binding, findings, edited_by)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) returning id`,
		old.ID, hash, next.Origin, next.SourceText, next.Description, t.InputSchema, list(t.Fields), next.WriteGuess, next.Write, t.Host, t.Binding,
		scan(next.Description, t.InputSchema, t.Host, others), actor)
	return true, err
}

// fingerprint 是接口定义里一个工具的摘要。只要它没变，就不用重新审核。
func fingerprint(t gateway.Tool) []byte {
	h := sha256.New()
	json.NewEncoder(h).Encode([]any{t.Description, t.InputSchema, t.Write, t.Host, t.Fields, t.Binding})
	return h.Sum(nil)
}

// otherTools 是其他服务的工具名。一个服务的说明里提到别人的工具，值得留意。
func (s *Service) otherTools(ctx context.Context, db store.DB, source int64) (map[string]bool, error) {
	rows, err := store.All[struct{ Name string }](ctx, db, `select distinct name from tools where source_id <> $1 and removed_at is null
		and name not in (select name from tools where source_id = $1) and name ~ '[_-]'`, source) // 单个常见单词当工具名的太多，不算
	out := map[string]bool{}
	for _, r := range rows {
		out[r.Name] = true
	}
	return out, err
}

func freeName(name string, used map[string]bool) string {
	for i := 2; used[name]; i++ {
		suffix := fmt.Sprintf("_%d", i)
		base := name[:min(len(name), 64-len(suffix))]
		if candidate := base + suffix; !used[candidate] {
			return candidate
		}
	}
	return name
}

// Run 定时去找新的服务，并检查接口定义有没有变化。几个副本可以同时跑，一个服务同一时间只会有一个在查。
func (s *Service) Run(ctx context.Context) {
	for {
		drain(ctx, s.scanOne)
		drain(ctx, s.adoptOne)
		drain(ctx, s.runOne)
		if err := s.creds.RotateKey(ctx, "系统", false); err != nil && ctx.Err() == nil {
			slog.Error("轮换签名密钥失败", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-time.After(30 * time.Second):
		}
	}
}

// runOne 检查一个到期的服务。没有到期的就返回假。
func (s *Service) runOne(ctx context.Context) bool {
	due, err := store.One[struct {
		ID   int64
		Name string
	}](ctx, s.db, `update sources set next_check_at = now() + interval '5 minutes' where id =
		(select id from sources where every_minutes > 0 and next_check_at <= now() order by next_check_at limit 1 for update skip locked) returning id, name`)
	if err != nil {
		if !errors.Is(err, store.ErrNone) && ctx.Err() == nil {
			slog.Error("查询待同步的上游服务失败", "err", err)
		}
		return false
	}
	switch n, err := s.check(ctx, due.ID, "系统"); {
	case err != nil && ctx.Err() == nil:
		slog.Warn("同步接口定义失败，继续使用已通过的版本", "source", due.Name, "err", err)
	case n > 0:
		slog.Info("接口有变更，等待审核", "source", due.Name, "changes", n)
	}
	return ctx.Err() == nil
}
