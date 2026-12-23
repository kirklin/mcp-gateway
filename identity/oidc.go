package identity

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

// OIDC 是 企业 IdP 的配置。
type OIDC struct {
	Issuer, ClientID, ClientSecret string

	Scopes     []string          // 默认 openid profile email
	NameClaim  string            // 用哪个字段当用户名，默认 email
	RolesClaim string            // 角色在哪个字段里，可以是 realm_access.roles 这样的路径，默认 roles
	RoleMap    map[string]string // 登录系统里的组 → 网关的角色，例如 platform-admins → admin
	Audience   string            // agent 直接拿公司签的 JWT 来时，除了 server 自己的地址，还认这个 audience
	HTTP       *http.Client
}

// provider 用到时才去连登录系统。它暂时连不上，不影响网关启动。
type provider struct {
	OIDC
	redirect string

	mu sync.Mutex
	p  *oidc.Provider
}

func newProvider(cfg OIDC, base string) *provider {
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}
	if cfg.NameClaim == "" {
		cfg.NameClaim = "email"
	}
	if cfg.RolesClaim == "" {
		cfg.RolesClaim = "roles"
	}
	return &provider{OIDC: cfg, redirect: base + "/login/callback"}
}

func (p *provider) get(ctx context.Context) (*oidc.Provider, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.p == nil {
		ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, p.HTTP), 10*time.Second)
		defer cancel()
		found, err := oidc.NewProvider(ctx, p.Issuer)
		if err != nil {
			return nil, fmt.Errorf("无法连接企业 IdP：%w", err)
		}
		p.p = found
	}
	return p.p, nil
}

func (p *provider) oauth(op *oidc.Provider) *oauth2.Config {
	return &oauth2.Config{ClientID: p.ClientID, ClientSecret: p.ClientSecret, Endpoint: op.Endpoint(), RedirectURL: p.redirect, Scopes: p.Scopes}
}

// HasOIDC 报告是不是接了公司的登录系统。
func (s *Service) HasOIDC() bool { return s.oidc != nil }

// LoginFlow 是登录到一半的进度。它加密后放在浏览器的 cookie 里，所以别人拿到回调地址也没用。
type LoginFlow struct {
	State, Nonce, Verifier string
	Next                   string // 登录后回到哪个页面
	Expires                time.Time
}

// StartLogin 返回要让浏览器跳去的地址。
func (s *Service) StartLogin(ctx context.Context, next string) (string, LoginFlow, error) {
	if s.oidc == nil {
		return "", LoginFlow{}, store.Problemf(404, "暂未接入企业 IdP")
	}
	op, err := s.oidc.get(ctx)
	if err != nil {
		return "", LoginFlow{}, err
	}
	f := LoginFlow{State: rand.Text(), Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier(), Next: next, Expires: time.Now().Add(10 * time.Minute)}
	return s.oidc.oauth(op).AuthCodeURL(f.State, oidc.Nonce(f.Nonce), oauth2.S256ChallengeOption(f.Verifier)), f, nil
}

// FinishLogin 处理登录系统跳回来的请求。
func (s *Service) FinishLogin(ctx context.Context, f LoginFlow, q url.Values) (*User, error) {
	if s.oidc == nil || f.State == "" || subtle.ConstantTimeCompare([]byte(f.State), []byte(q.Get("state"))) != 1 || time.Now().After(f.Expires) {
		return nil, store.Problemf(400, "登录已失效，请重新登录")
	}
	if e := q.Get("error"); e != "" {
		why, detail := gateway.Refusal(e, q.Get("error_description"))
		slog.Warn("SSO 登录失败", "err", detail)
		return nil, store.Problemf(400, "登录失败：%s", cleanLabel(why, "请重新登录"))
	}
	op, err := s.oidc.get(ctx)
	if err != nil {
		return nil, err
	}
	ctx = oidc.ClientContext(ctx, s.oidc.HTTP)
	tok, err := s.oidc.oauth(op).Exchange(ctx, q.Get("code"), oauth2.VerifierOption(f.Verifier))
	if err != nil {
		return nil, fmt.Errorf("换取令牌：%w", err)
	}
	raw, _ := tok.Extra("id_token").(string)
	id, err := op.Verifier(&oidc.Config{ClientID: s.oidc.ClientID}).Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("验证 ID Token：%w", err)
	}
	if subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(f.Nonce)) != 1 {
		return nil, store.Problemf(400, "登录已失效，请重新登录")
	}
	c, err := s.oidc.claims(id)
	if err != nil {
		return nil, err
	}
	uid, err := s.ensure(ctx, c)
	if err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(ctx, `update users set claim_roles = $2 where id = $1`, uid, c.roles); err != nil {
		return nil, err
	}
	return s.loggedIn(ctx, uid)
}

// claims 是从登录系统签的令牌里取出来的身份。
type claims struct {
	subject, name string
	roles         []string
	chain         []string // 经过了哪些智能体，离用户近的在前
	acted         bool     // 登录系统写明了是谁在代表用户。没写的话，只知道令牌是哪个应用拿到的
}

func (p *provider) claims(t *oidc.IDToken) (c claims, err error) {
	var all map[string]any
	if err := t.Claims(&all); err != nil {
		return c, err
	}
	str := func(k string) string { s, _ := all[k].(string); return s }
	if p.NameClaim == "email" && all["email_verified"] == false {
		return c, store.Problemf(403, "邮箱未验证，无法登录")
	}
	if c.name = str(p.NameClaim); c.name == "" {
		c.name = t.Subject // 给程序签的令牌里没有邮箱
	}
	if c.name, err = cleanName(c.name); err != nil {
		return c, err
	}
	c.subject = t.Issuer + "|" + t.Subject
	var more struct {
		Act *gateway.Actor `json:"act"`
	}
	t.Claims(&more) // act 的格式不对，就当没有
	if c.chain = more.Act.Chain(); len(c.chain) > maxChain {
		return c, store.Problemf(400, "委托链超过%d个智能体", maxChain)
	}
	if c.acted = len(c.chain) > 0; !c.acted {
		if app := cmp.Or(str("azp"), str("client_id")); app != "" {
			c.chain = []string{app}
		}
	}
	for i := range c.chain {
		c.chain[i] = cleanLabel(c.chain[i], "未命名的客户端")
	}
	var v any = all
	for part := range strings.SplitSeq(p.RolesClaim, ".") {
		m, _ := v.(map[string]any)
		v = m[part]
	}
	var from []string
	switch v := v.(type) {
	case string:
		from = strings.Fields(v)
	case []any:
		for _, r := range v {
			if r, ok := r.(string); ok {
				from = append(from, r)
			}
		}
	}
	for _, r := range from {
		if mapped := p.RoleMap[r]; mapped != "" {
			c.roles = append(c.roles, mapped)
		}
		// 登录系统里恰好叫 admin 的组，不一定是这个网关的管理员。内置角色只能通过 RoleMap 给。
		if !slices.Contains([]string{Admin, Editor, Viewer}, r) {
			c.roles = append(c.roles, r)
		}
	}
	c.roles, err = cleanRoles(c.roles)
	return c, err
}

// ensure 找到这个人，第一次来就建一个。认的是登录系统里的编号，不是名字：
// 名字可能被别人重新用上，也可能和本地账号重名。
func (s *Service) ensure(ctx context.Context, c claims) (int64, error) {
	if _, err := s.db.Exec(ctx, `insert into users (name, subject) values ($1, $2) on conflict do nothing`, c.name, c.subject); err != nil {
		return 0, err
	}
	row, err := store.One[struct {
		ID       int64
		Disabled bool
	}](ctx, s.db, `select id, disabled from users where subject = $1`, c.subject)
	switch {
	case errors.Is(err, store.ErrNone):
		return 0, store.Problemf(409, "用户名%q已被其他账号使用，请联系管理员", c.name)
	case err != nil:
		return 0, err
	case row.Disabled:
		return 0, store.Problemf(403, "账号已停用，请联系管理员")
	}
	return row.ID, nil
}

// verifyJWT 验证 企业 IdP 直接签给 agent 的令牌。
func (s *Service) verifyJWT(ctx context.Context, token, resource string) (caller gateway.Caller, expires time.Time, err error) {
	t, c, err := s.company(ctx, token)
	if err != nil {
		return caller, expires, err
	}
	if !slices.Contains(t.Audience, resource) && (s.oidc.Audience == "" || !slices.Contains(t.Audience, s.oidc.Audience)) {
		return caller, expires, errors.New("令牌不适用于该 MCP Server")
	}
	k, err := s.person(ctx, c)
	if err != nil {
		return caller, expires, err
	}
	caller = gateway.Caller{ID: k.UserID, User: k.UserName, Roles: k.Roles}
	if last := len(k.Chain) - 1; last >= 0 {
		caller.Agent, caller.Via = k.Chain[last], k.Chain[:last]
	}
	return caller, t.Expiry, nil
}
