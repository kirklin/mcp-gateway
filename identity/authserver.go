package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

// 这个文件是给 MCP 客户端用的授权服务器：客户端打开浏览器，用户登录并同意，客户端拿到令牌，不用手抄。
// 登录本身还是走控制台的登录页，所以公司的登录系统照样能用。

const (
	accessTTL = time.Hour
	grantTTL  = 30 * 24 * time.Hour // 每隔这么久要重新登录一次
	codeTTL   = time.Minute
)

// AuthServerMetadata 告诉客户端各个地址在哪儿（RFC 8414）。
func (s *Service) AuthServerMetadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{
		"issuer":                                           s.base,
		"authorization_endpoint":                           s.base + "/oauth/authorize",
		"token_endpoint":                                   s.base + "/oauth/token",
		"registration_endpoint":                            s.base + "/oauth/register",
		"revocation_endpoint":                              s.base + "/oauth/revoke",
		"userinfo_endpoint":                                s.base + "/oauth/userinfo",
		"response_types_supported":                         []string{"code"},
		"grant_types_supported":                            []string{"authorization_code", "refresh_token", "client_credentials", grantExchange},
		"token_endpoint_auth_methods_supported":            []string{"none", "client_secret_basic", "client_secret_post", "private_key_jwt"},
		"token_endpoint_auth_signing_alg_values_supported": []string{"RS256", "ES256", "ES384", "PS256", "EdDSA"},
		"jwks_uri":                                         s.base + "/.well-known/jwks.json",
		"code_challenge_methods_supported":                 []string{"S256"},
		"client_id_metadata_document_supported":            true,
		"authorization_response_iss_parameter_supported":   true,
	})
}

type client struct {
	ID           string
	Name         string
	RedirectURIs []string `db:"redirect_uris"`
	Registered   bool     `db:"-"` // 是管理员注册的智能体，不是自己报上来的
}

// Register 让客户端自己注册（RFC 7591）。新规范更推荐用网址当编号，但很多客户端还在用这个。
func (s *Service) Register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RedirectURIs []string `json:"redirect_uris"`
		ClientName   string   `json:"client_name"`
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if s.tries.Take("register "+host, 20) > 0 {
		oauthError(w, 429, "temporarily_unavailable", "操作过于频繁，请稍后重试")
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		oauthError(w, 400, "invalid_client_metadata", "请求格式错误，仅支持 JSON")
		return
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > 10 || slices.ContainsFunc(in.RedirectURIs, func(u string) bool { return !okRedirect(u) }) {
		oauthError(w, 400, "invalid_redirect_uri", "回调地址需使用 https，或指向本机")
		return
	}
	c := client{ID: "c_" + rand.Text(), Name: cleanLabel(in.ClientName, "未命名的客户端"), RedirectURIs: in.RedirectURIs}
	if _, err := s.db.Exec(r.Context(), `insert into clients (id, name, redirect_uris) values ($1, $2, $3)`, c.ID, c.Name, c.RedirectURIs); err != nil {
		oauthFail(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{
		"client_id": c.ID, "client_id_issued_at": time.Now().Unix(), "client_name": c.Name, "redirect_uris": c.RedirectURIs,
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none",
	})
}

// okRedirect 只允许三种跳转地址：https、本机的 http，以及桌面应用自己的协议（例如 cursor://）。
func okRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || len(raw) > 2000 {
		return false
	}
	switch u.Scheme {
	case "https":
		return u.Host != ""
	case "http":
		return isLoopback(u)
	case "", "javascript", "data", "vbscript", "file", "blob", "about", "view-source", "ftp", "ws", "wss":
		return false
	}
	return u.Host != "" || strings.Contains(u.Scheme, ".")
}

func isLoopback(u *url.URL) bool {
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

// sameRedirect 比较跳转地址。本机地址的端口是客户端临时选的，允许不一样（RFC 8252 第 7.3 节）。
func sameRedirect(registered, got string) bool {
	if registered == got {
		return true
	}
	a, err := url.Parse(registered)
	b, err2 := url.Parse(got)
	return err == nil && err2 == nil && a.Scheme == "http" && b.Scheme == "http" && isLoopback(a) &&
		a.Hostname() == b.Hostname() && a.Path == b.Path && a.RawQuery == b.RawQuery && b.User == nil && b.Fragment == ""
}

// client 查出客户端。编号是 https 网址的，去那个网址读它的注册信息。
func (s *Service) client(ctx context.Context, id string) (client, error) {
	if isAgent(id) {
		c, err := store.One[client](ctx, s.db, `select id, title as name, redirect_uris from agents where id = $1 and not disabled`, id)
		if errors.Is(err, store.ErrNone) {
			return c, store.Problemf(400, "智能体%q不存在或已停用", id)
		}
		c.Registered = true
		return c, err
	}
	if !strings.HasPrefix(id, "https://") {
		c, err := store.One[client](ctx, s.db, `select id, name, redirect_uris from clients where id = $1`, id)
		if errors.Is(err, store.ErrNone) {
			return c, store.Problemf(400, "客户端注册信息不存在或已过期，请在客户端中重新连接")
		}
		return c, err
	}
	bad := store.Problemf(400, "读取客户端元数据失败：%s", id)
	if u, err := url.Parse(id); err != nil || u.Path == "" || u.Path == "/" || u.Fragment != "" || u.User != nil {
		return client{}, bad
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return client{}, bad
	}
	req.Header.Set("Accept", "application/json")
	res, err := s.http.Do(req)
	if err != nil {
		slog.Warn("读取客户端元数据失败", "client", id, "err", err)
		return client{}, bad
	}
	defer res.Body.Close()
	var doc struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&doc) != nil || doc.ClientID != id {
		return client{}, bad
	}
	return client{ID: id, Name: cleanLabel(doc.ClientName, req.URL.Host), RedirectURIs: slices.DeleteFunc(doc.RedirectURIs, func(u string) bool { return !okRedirect(u) })}, nil
}

// AuthRequest 是核对过的授权请求，等用户决定。
type AuthRequest struct {
	Client, Name string // 客户端的编号和名字
	Registered   bool   // 注册过的，名字可信；否则名字是它自称的
	Redirect     string
	State        string
	Challenge    string
	Resource     string
	User         int64
	Expires      time.Time
}

// All 报告客户端要的是不是全部工具。注册过的智能体拿到的令牌是写给它自己的，用哪个 MCP Server 时再换。
func (a *AuthRequest) All() bool {
	return a.Server() == gateway.DiscoverSlug || !strings.HasSuffix(a.Resource, "/mcp")
}

// Server 是客户端想用的那个 server。
func (a *AuthRequest) Server() string {
	u, _ := url.Parse(a.Resource)
	return strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/mcp")
}

// Target 说明授权之后会把令牌交给谁。客户端的名字是它自己写的，不能全信，所以要把这个也给用户看。
func (a *AuthRequest) Target() string {
	u, _ := url.Parse(a.Redirect)
	switch {
	case isLoopback(u):
		return "本机应用"
	case u.Scheme != "https":
		return "本机应用 " + u.Scheme
	}
	return "网站 " + u.Host
}

// Site 是客户端的网站。编号是网址的客户端才有：网关去那里读过它的注册信息，所以这个不是自称的。
func (a *AuthRequest) Site() string {
	if u, err := url.Parse(a.Client); err == nil && u.Scheme == "https" {
		return u.Host
	}
	return ""
}

// Refuse 是拒绝之后要跳回去的地址。
func (a *AuthRequest) Refuse(code, desc string) string {
	return a.back(url.Values{"error": {code}, "error_description": {desc}}, "")
}

func (a *AuthRequest) back(q url.Values, issuer string) string {
	u, _ := url.Parse(a.Redirect)
	all := u.Query()
	for k, v := range q {
		all[k] = v
	}
	if a.State != "" {
		all.Set("state", a.State)
	}
	if issuer != "" {
		all.Set("iss", issuer) // 让客户端确认是谁在回答，防止几个授权服务器被人混淆（RFC 9207）
	}
	u.RawQuery = all.Encode()
	return u.String()
}

// ParseAuth 核对客户端的授权请求。
//
// 返回的错误要显示在网页上，不能跳走，因为这时还不能确定跳转地址是可信的。
// back 不为空表示客户端可信，但请求有问题，应该跳回去告诉它。
func (s *Service) ParseAuth(ctx context.Context, u *User, q url.Values) (a *AuthRequest, back string, err error) {
	c, err := s.client(ctx, q.Get("client_id"))
	if err != nil {
		return nil, "", err
	}
	a = &AuthRequest{Client: c.ID, Name: c.Name, Registered: c.Registered, Redirect: q.Get("redirect_uri"), State: q.Get("state"), Challenge: q.Get("code_challenge"),
		Resource: strings.TrimSuffix(q.Get("resource"), "/"), User: u.ID, Expires: time.Now().Add(10 * time.Minute)}
	if a.Redirect == "" && len(c.RedirectURIs) == 1 {
		a.Redirect = c.RedirectURIs[0]
	}
	if !okRedirect(a.Redirect) || !slices.ContainsFunc(c.RedirectURIs, func(r string) bool { return sameRedirect(r, a.Redirect) }) {
		return nil, "", store.Problemf(400, "回调地址与注册信息不一致，已拒绝")
	}
	self := gateway.AgentURL(s.base, c.ID)
	if c.Registered && a.Resource == "" {
		a.Resource = self
	}
	slug := s.slug(a.Resource)
	switch {
	case q.Get("response_type") != "code":
		return nil, a.Refuse("unsupported_response_type", "仅支持 code"), nil
	case q.Get("code_challenge_method") != "S256" || len(a.Challenge) != 43:
		return nil, a.Refuse("invalid_request", "需使用 PKCE，方法为 S256"), nil
	case c.Registered && a.Resource == self:
	case slug == "" || slug != gateway.DiscoverSlug && !s.known(slug):
		return nil, a.Refuse("invalid_target", "resource 需为 MCP Server 的端点"), nil
	}
	return a, "", nil
}

const codePurpose = "oauth code"

// code 是授权码的内容。它加密后直接交给客户端，不用存库。
type code struct {
	AuthRequest
	ID string
}

// Grant 在用户同意之后签发授权码，返回要跳回去的地址。
func (s *Service) Grant(u *User, a *AuthRequest) (string, error) {
	if a.User != u.ID || time.Now().After(a.Expires) {
		return "", store.Problemf(400, "请求已失效，请在客户端中重新连接")
	}
	c := code{AuthRequest: *a, ID: "code " + rand.Text()}
	c.Expires = time.Now().Add(codeTTL)
	sealed, err := s.db.Seal(codePurpose, c)
	if err != nil {
		return "", err
	}
	return a.back(url.Values{"code": {base64.RawURLEncoding.EncodeToString(sealed)}}, s.base), nil
}

// Token 发令牌：用户登录后授权的、注册过的智能体自己要的，以及接力时换的。
func (s *Service) Token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/x-www-form-urlencoded" || r.ParseForm() != nil {
		oauthError(w, 400, "invalid_request", "请求格式错误，仅支持表单")
		return
	}
	var out map[string]any
	who, err := s.authenticate(r.Context(), r)
	if err != nil {
		oauthFail(w, err)
		return
	}
	f := r.PostForm
	if who != nil {
		f.Set("client_id", who.ID) // 用密钥或身份令牌证明过的，表单里可以不写
	}
	switch f.Get("grant_type") {
	case "authorization_code":
		out, err = s.redeem(r.Context(), f)
	case "refresh_token":
		out, err = s.refresh(r.Context(), f)
	case "client_credentials":
		out, err = s.alone(r.Context(), who, f)
	case grantExchange:
		out, err = s.exchange(r.Context(), who, f)
	default:
		err = &refusal{"unsupported_grant_type", "不支持该 grant_type"}
	}
	if err != nil {
		oauthFail(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Service) redeem(ctx context.Context, f url.Values) (map[string]any, error) {
	bad := store.Problemf(400, "授权码无效或已过期")
	raw, err := base64.RawURLEncoding.DecodeString(f.Get("code"))
	var c code
	if err != nil || s.db.Unseal(codePurpose, raw, &c) != nil || time.Now().After(c.Expires) {
		return nil, bad
	}
	sum := sha256.Sum256([]byte(f.Get("code_verifier")))
	if subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(c.Challenge)) != 1 ||
		f.Get("client_id") != c.Client || f.Get("redirect_uri") != "" && f.Get("redirect_uri") != c.Redirect {
		return nil, bad
	}
	if res := strings.TrimSuffix(f.Get("resource"), "/"); res != "" && res != c.Resource {
		return nil, store.Problemf(400, "resource 与授权时不一致")
	}
	var out map[string]any
	err = s.db.Tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into once (id, expires_at) values ($1, now() + interval '10 minutes') on conflict do nothing`, c.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 { // 授权码被用了第二次，可能泄露了，把第一次发出的令牌也作废
			if _, err := tx.Exec(ctx, `delete from tokens where grant_id = $1`, c.ID); err != nil {
				return err
			}
			return store.Notify(ctx, tx, store.AuthChanged)
		}
		if _, err := store.Value[int64](ctx, tx, `select id from users where id = $1 and not disabled`, c.User); err != nil {
			return bad
		}
		name := c.Name
		if c.Registered {
			name = "@" + c.Client
		}
		out, err = issue(ctx, tx, grant{User: c.User, Name: name, Client: c.Client, Resource: c.Resource, ID: c.ID, Until: time.Now().Add(grantTTL)})
		return err
	})
	if err == nil && out == nil {
		return nil, bad
	}
	return out, err
}

// refreshGrace 之内，同一个刷新令牌可以再用一次：客户端可能没收到上次的回答，不能因此让用户重新登录。
const refreshGrace = 30 * time.Second

func (s *Service) refresh(ctx context.Context, f url.Values) (map[string]any, error) {
	bad := store.Problemf(400, "刷新令牌无效或已过期，请重新登录")
	var out map[string]any
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		t, err := store.One[struct {
			ID, UserID               int64
			Name, ClientID, Resource string
			GrantID                  string
			ExpiresAt                time.Time
			Replayed                 bool
		}](ctx, tx, `select t.id, t.user_id, t.name, t.client_id, t.resource, t.grant_id, t.expires_at, coalesce(t.used_at < now() - $2::interval, false) as replayed
			from tokens t join users u on u.id = t.user_id where t.hash = $1 and t.kind = 'refresh' and t.expires_at > now() and not u.disabled for update of t`,
			digest(f.Get("refresh_token")), refreshGrace)
		if errors.Is(err, store.ErrNone) {
			return bad
		} else if err != nil {
			return err
		}
		if t.ClientID != f.Get("client_id") {
			return bad
		}
		if res := strings.TrimSuffix(f.Get("resource"), "/"); res != "" && res != t.Resource {
			return store.Problemf(400, "resource 与授权时不一致")
		}
		if t.Replayed { // 早就换过的令牌又出现了，说明有人偷了一份，整个授权作废
			if _, err := tx.Exec(ctx, `delete from tokens where grant_id = $1`, t.GrantID); err != nil {
				return err
			}
			return store.Notify(ctx, tx, store.AuthChanged)
		}
		if _, err := tx.Exec(ctx, `update tokens set used_at = coalesce(used_at, now()) where id = $1`, t.ID); err != nil {
			return err
		}
		out, err = issue(ctx, tx, grant{User: t.UserID, Name: t.Name, Client: t.ClientID, Resource: t.Resource, ID: t.GrantID, Until: t.ExpiresAt})
		return err
	})
	if err == nil && out == nil {
		return nil, bad
	}
	return out, err
}

type grant struct {
	User                       int64
	Name, Client, Resource, ID string
	Until                      time.Time
}

func issue(ctx context.Context, tx pgx.Tx, g grant) (map[string]any, error) {
	access, refresh := accessPrefix+rand.Text(), refreshPrefix+rand.Text()
	expires := time.Now().Add(accessTTL)
	if expires.After(g.Until) {
		expires = g.Until
	}
	_, err := tx.Exec(ctx, `insert into tokens (hash, user_id, kind, name, client_id, resource, grant_id, expires_at) values
		($1, $3, 'access', $4, $5, $6, $7, $8), ($2, $3, 'refresh', $4, $5, $6, $7, $9)`,
		digest(access), digest(refresh), g.User, g.Name, g.Client, g.Resource, g.ID, expires, g.Until)
	return map[string]any{
		"access_token": access, "refresh_token": refresh, "token_type": "Bearer", "expires_in": int(time.Until(expires).Seconds()),
	}, err
}

// Revoke 让客户端交还授权（RFC 7009）。令牌不存在也算成功。
func (s *Service) Revoke(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	r.ParseForm()
	who, err := s.authenticate(r.Context(), r)
	if err != nil {
		oauthFail(w, err)
		return
	}
	client := r.PostFormValue("client_id")
	if who != nil {
		client = who.ID
	}
	err = s.db.Tx(r.Context(), func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `delete from tokens where kind <> 'personal' and client_id = $2 and grant_id = (select grant_id from tokens where hash = $1)`,
			digest(r.PostFormValue("token")), client)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return store.Notify(r.Context(), tx, store.AuthChanged)
	})
	if err != nil {
		oauthFail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{})
}

// UserInfo 告诉拿着令牌的一方这是谁的、什么时候到期。命令行用它显示当前账号。
func (s *Service) UserInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	c, expires, err := s.Verify(r.Context(), token, s.base+"/"+gateway.DiscoverSlug+"/mcp")
	if errors.Is(err, gateway.ErrUnavailable) {
		oauthFail(w, err)
		return
	} else if err != nil {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		oauthError(w, 401, "invalid_token", "令牌无效、已过期或已吊销")
		return
	}
	writeJSON(w, 200, map[string]any{"sub": c.User, "agent": c.Agent, "via": append([]string{}, c.Via...), "expires_at": expires})
}

func oauthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

func oauthFail(w http.ResponseWriter, err error) {
	var bad *refusal
	var no *store.Problem
	switch {
	case errors.As(err, &bad) && bad.code == "invalid_client":
		w.Header().Set("WWW-Authenticate", "Basic")
		oauthError(w, 401, bad.code, bad.text)
	case errors.As(err, &bad):
		oauthError(w, 400, bad.code, bad.text)
	case errors.As(err, &no):
		oauthError(w, 400, "invalid_grant", no.Text)
	case errors.Is(err, gateway.ErrUnavailable):
		slog.Error("暂无法校验令牌", "err", err)
		oauthError(w, 503, "temporarily_unavailable", "暂无法校验令牌，请稍后重试")
	default:
		slog.Error("授权服务器出错", "err", err)
		oauthError(w, 500, "server_error", "网关内部错误，请稍后重试")
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
