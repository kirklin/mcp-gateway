package identity

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

// Agent 是注册过的智能体。
//
// 没注册的智能体，名字是自己起的，只能当参考。注册过的每次都要拿出证明：密钥，或运行环境签发的令牌。
// 它在访问策略和记录里写成 @名称。别的名字都不能以 @ 开头，所以谁也冒充不了。
type Agent struct {
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	Owners       []string   `json:"owners"`
	HasSecret    bool       `json:"hasSecret"`
	OldUntil     *time.Time `json:"oldUntil"` // 换掉的旧密钥还能用到什么时候
	Issuer       string     `json:"issuer"`   // 用运行环境签发的令牌证明身份时，由谁签发
	Subject      string     `json:"subject"`  // 以及令牌里的 sub
	Audiences    []string   `json:"audiences"`
	RedirectURIs []string   `json:"redirectUris" db:"redirect_uris"`
	Disabled     bool       `json:"disabled"`
	UsedAt       *time.Time `json:"usedAt"`
	CreatedBy    string     `json:"createdBy"`
	CreatedAt    time.Time  `json:"createdAt"`
}

const agentColumns = `id, title, owners, secret is not null as has_secret, case when old_until > now() then old_until end as old_until,
	coalesce(issuer, '') as issuer, coalesce(subject, '') as subject, audiences, redirect_uris, disabled, used_at, created_by, created_at`

const (
	secretPrefix = "mgs_"         // 智能体的密钥
	secretGrace  = 24 * time.Hour // 换密钥之后，旧的再留这么久
)

// Name 是它在访问策略和记录里的写法。
func (a *Agent) Name() string { return "@" + a.ID }

// Agents 列出全部注册过的智能体。
func (s *Service) Agents(ctx context.Context) ([]Agent, error) {
	return store.All[Agent](ctx, s.db, `select `+agentColumns+` from agents order by id`)
}

// AgentInput 是注册时填写的内容。
type AgentInput struct {
	ID, Title                       string
	Owners, Audiences, RedirectURIs []string
	Issuer, Subject                 string // 都不填就用密钥
	Disabled                        bool
}

// SaveAgent 注册或修改一个智能体。需要新密钥时返回它，只有这一次能看到。
func (s *Service) SaveAgent(ctx context.Context, actor string, create bool, in AgentInput) (secret string, err error) {
	in.ID = strings.ToLower(strings.TrimSpace(in.ID))
	if create {
		// 名称会写进网址，和 MCP Server 的地址不能混：MCP Server 的地址都以 /mcp 结尾。
		if len(in.ID) > 40 || in.ID == "" || in.ID == "mcp" || strings.HasPrefix(in.ID, "-") || strings.ContainsFunc(in.ID, func(c rune) bool {
			return c != '-' && (c < '0' || c > '9') && (c < 'a' || c > 'z')
		}) {
			return "", store.Problemf(400, "名称仅支持小写字母、数字和 -，最多40个字符")
		}
	}
	in.Title, in.Owners = cleanLabel(in.Title, in.ID), CleanOwners(in.Owners)
	in.Issuer, in.Subject = strings.TrimSpace(in.Issuer), strings.TrimSpace(in.Subject)
	in.Audiences, in.RedirectURIs = trimmed(in.Audiences), trimmed(in.RedirectURIs)
	if in.Issuer != "" || in.Subject != "" {
		u, err := url.Parse(in.Issuer)
		if err != nil || u.Host == "" || u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u)) {
			return "", store.Problemf(400, "签发方（Issuer）需为 https 地址")
		}
		if in.Subject == "" {
			return "", store.Problemf(400, "请填写主体（Subject）")
		}
	}
	for _, u := range in.RedirectURIs {
		if !okRedirect(u) {
			return "", store.Problemf(400, "回调地址需使用 https，或指向本机：%s", u)
		}
	}
	for _, v := range in.Audiences {
		if strings.HasPrefix(v, s.base) || s.oidc != nil && (v == s.oidc.ClientID || v == s.oidc.Audience) {
			return "", store.Problemf(400, "%s 是网关的客户端 ID，请填写智能体的客户端 ID", v)
		}
	}
	err = s.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(7203454)`); err != nil { // 同一个客户端 ID 不能同时归两个智能体
			return err
		}
		taken, err := store.All[struct{ ID string }](ctx, tx, `select id from agents where audiences && $1 and id <> $2`, in.Audiences, in.ID)
		if err != nil {
			return err
		}
		if len(taken) > 0 {
			return store.Problemf(409, "该客户端 ID 已用于智能体%q", taken[0].ID)
		}
		action := "修改智能体"
		if create {
			action = "注册智能体"
			_, err = tx.Exec(ctx, `insert into agents (id, created_by) values ($1, $2)`, in.ID, actor)
			if err != nil {
				return store.Explain(err, fmt.Sprintf("名称%q已被使用", in.ID), "")
			}
		}
		had, err := store.Value[bool](ctx, tx, `update agents set title = $2, owners = $3, issuer = nullif($4, ''), subject = nullif($5, ''), audiences = $6, redirect_uris = $7, disabled = $8
			where id = $1 returning secret is not null`, in.ID, in.Title, in.Owners, in.Issuer, in.Subject, in.Audiences, in.RedirectURIs, in.Disabled)
		if errors.Is(err, store.ErrNone) {
			return store.Problemf(404, "该智能体不存在")
		} else if err != nil {
			return store.Explain(err, "该签发方和主体已用于其他智能体", "")
		}
		switch {
		case in.Issuer != "": // 换成了别的证明方式，密钥就不能再用
			_, err = tx.Exec(ctx, `update agents set secret = null, old_secret = null, old_until = null where id = $1`, in.ID)
		case !had:
			secret = secretPrefix + rand.Text()
			_, err = tx.Exec(ctx, `update agents set secret = $2 where id = $1`, in.ID, digest(secret))
		}
		if err != nil {
			return err
		}
		if err := store.Record(ctx, tx, actor, action, "@"+in.ID, map[string]any{"title": in.Title, "owners": in.Owners, "issuer": in.Issuer, "subject": in.Subject,
			"audiences": in.Audiences, "redirectUris": in.RedirectURIs, "disabled": in.Disabled}); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.AuthChanged)
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

// RotateSecret 换一个密钥，管理员和负责人都可以换。旧的再留一天，让正在运行的智能体有时间换上新的。
func (s *Service) RotateSecret(ctx context.Context, u *User, id string) (string, error) {
	secret := secretPrefix + rand.Text()
	return secret, s.db.Tx(ctx, func(tx pgx.Tx) error {
		a, err := store.One[Agent](ctx, tx, `select `+agentColumns+` from agents where id = $1 for update`, id)
		switch {
		case errors.Is(err, store.ErrNone):
			return store.Problemf(404, "该智能体不存在")
		case err != nil:
			return err
		case !u.Is() && !u.Owns(a.Owners):
			return store.Problemf(403, "仅管理员和负责人可以轮换密钥")
		case !a.HasSecret:
			return store.Problemf(400, "该智能体未使用密钥")
		}
		if _, err := tx.Exec(ctx, `update agents set old_secret = secret, old_until = now() + $3::interval, secret = $2 where id = $1`, id, digest(secret), secretGrace); err != nil {
			return err
		}
		return store.Record(ctx, tx, u.Name, "轮换密钥", "@"+id, nil)
	})
}

// DeleteAgent 删除一个智能体。它经手的令牌立即失效，用户给它的授权也一起撤掉。
func (s *Service) DeleteAgent(ctx context.Context, actor, id string) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		// 规则留着的话，以后谁再用同样的名称注册，就白得了这些权限。
		used, err := store.Value[bool](ctx, tx, `select exists (select 1 from policies where agent = $1)`, "@"+id)
		if err != nil {
			return err
		}
		if used {
			return store.Problemf(409, "访问策略中正在引用该智能体，请先删除策略")
		}
		tag, err := tx.Exec(ctx, `delete from agents where id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return store.Problemf(404, "该智能体不存在")
		}
		if _, err := tx.Exec(ctx, `delete from tokens where client_id = $1`, id); err != nil {
			return err
		}
		if err := store.Record(ctx, tx, actor, "删除智能体", "@"+id, nil); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.AuthChanged)
	})
}

// trimmed 去掉空白、空行和重复的。
func trimmed(in []string) []string {
	out := []string{}
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// 注册过的智能体的客户端 ID 就是它的名称。另外两种客户端的，一种以 c_ 开头，一种是网址。
func isAgent(client string) bool {
	return client != "" && !strings.HasPrefix(client, "c_") && !strings.HasPrefix(client, "https://")
}

// refusal 是要按规范回给客户端的错误（RFC 6749 第 5.2 节）。
type refusal struct{ code, text string }

func (r *refusal) Error() string { return r.text }

const (
	assertJWT    = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" // RFC 7523，Kubernetes 的服务账号令牌用这个
	assertSPIFFE = "urn:ietf:params:oauth:client-assertion-type:jwt-spiffe"
)

// authenticate 核实是哪个注册过的智能体。没带证明的返回空，按公开客户端处理。
func (s *Service) authenticate(ctx context.Context, r *http.Request) (*Agent, error) {
	f := r.PostForm
	if f.Get("client_assertion") != "" {
		return s.byAssertion(ctx, f)
	}
	id, secret, basic := r.BasicAuth()
	if basic { // 规范要求先做一次网址编码
		var err, err2 error
		id, err = url.QueryUnescape(id)
		secret, err2 = url.QueryUnescape(secret)
		if errors.Join(err, err2) != nil || f.Get("client_id") != "" && f.Get("client_id") != id {
			return nil, &refusal{"invalid_client", "客户端 ID 或密钥错误"}
		}
	} else {
		id, secret = f.Get("client_id"), f.Get("client_secret")
	}
	if !basic && secret == "" && !isAgent(id) {
		return nil, nil
	}
	a, err := store.One[Agent](ctx, s.db, `update agents set used_at = now() where id = $1 and not disabled and (secret = $2 or old_secret = $2 and old_until > now()) returning `+agentColumns, id, digest(secret))
	if errors.Is(err, store.ErrNone) {
		return nil, &refusal{"invalid_client", "客户端 ID 或密钥错误"}
	} else if err != nil {
		return nil, err
	}
	return &a, nil
}

// byAssertion 用运行环境签发的令牌认出智能体。这样它不用保管密钥，也就不会泄露。
func (s *Service) byAssertion(ctx context.Context, f url.Values) (*Agent, error) {
	bad := &refusal{"invalid_client", "身份令牌无效"}
	if kind := f.Get("client_assertion_type"); kind != assertJWT && kind != assertSPIFFE {
		return nil, &refusal{"invalid_request", "client_assertion_type 无效"}
	}
	raw := f.Get("client_assertion")
	said, err := peek(raw)
	if err != nil {
		return nil, bad
	}
	// 先看是不是注册过的，再去找签发方核对。没注册的地址一律不访问。
	a, err := store.One[Agent](ctx, s.db, `select `+agentColumns+` from agents where issuer = $1 and subject = $2 and not disabled`, said.Issuer, said.Subject)
	if errors.Is(err, store.ErrNone) || err == nil && f.Get("client_id") != "" && f.Get("client_id") != a.ID {
		return nil, bad
	} else if err != nil {
		return nil, err
	}
	p, _ := s.issuers.LoadOrStore(a.Issuer, &provider{OIDC: OIDC{Issuer: a.Issuer, HTTP: s.internal}})
	op, err := p.(*provider).get(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w：%w", gateway.ErrUnavailable, err)
	}
	t, err := op.VerifierContext(oidc.ClientContext(ctx, s.internal), &oidc.Config{SkipClientIDCheck: true}).Verify(ctx, raw)
	if err == nil && !slices.Contains(t.Audience, s.base) && !slices.Contains(t.Audience, s.base+"/oauth/token") {
		err = fmt.Errorf("aud 需为 %s，实际为 %s", s.base, strings.Join(t.Audience, "、"))
	}
	if err != nil {
		slog.Warn("智能体的身份令牌无效", "agent", a.ID, "err", err)
		return nil, bad
	}
	_, err = s.db.Exec(ctx, `update agents set used_at = now() where id = $1`, a.ID)
	return &a, err
}

// peek 看一眼令牌自称是谁签发的。没有验过，只能用来决定找谁验。
func peek(token string) (said jwt.Claims, err error) {
	t, err := jwt.ParseSigned(token, []jose.SignatureAlgorithm{jose.RS256, jose.RS384, jose.RS512, jose.PS256, jose.PS384, jose.PS512, jose.ES256, jose.ES384, jose.ES512, jose.EdDSA})
	if err == nil {
		err = t.UnsafeClaimsWithoutVerification(&said)
	}
	return said, err
}

// registered 把调用链里的名字换成注册过的写法：企业 IdP 的客户端 ID 换成 @名称，其他的照旧。
// 里面有停用或已删除的，整条链都不能用。
func (s *Service) registered(ctx context.Context, chain []string) ([]string, error) {
	ids := []string{}
	for _, name := range chain {
		if id, ok := strings.CutPrefix(name, "@"); ok {
			ids = append(ids, id)
		}
	}
	type row struct {
		ID        string
		Audiences []string
		Disabled  bool
	}
	rows, err := store.All[row](ctx, s.db, `select id, audiences, disabled from agents where id = any($1) or audiences && $2`, ids, append([]string{}, chain...))
	if err != nil {
		return nil, err
	}
	out := make([]string, len(chain))
	for i, name := range chain {
		id, known := strings.CutPrefix(name, "@")
		at := slices.IndexFunc(rows, func(r row) bool { return known && r.ID == id || !known && slices.Contains(r.Audiences, name) })
		switch {
		case at >= 0 && rows[at].Disabled:
			return nil, store.Problemf(401, "智能体%q已停用", rows[at].ID)
		case at >= 0:
			out[i] = "@" + rows[at].ID
		case known:
			return nil, store.Problemf(401, "智能体%q不存在", id)
		default:
			out[i] = name
		}
	}
	return out, nil
}
