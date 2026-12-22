package credential

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"mcp-gateway/store"
)

// List 列出全部凭证，不含密钥。
func (s *Service) List(ctx context.Context) ([]Credential, error) {
	return store.All[Credential](ctx, s.db, `select `+columns+` from credentials c order by c.name`)
}

// Save 新建或修改一份凭证。secret 为空表示不改原来的密钥。
//
// user 类只填 Resource 的话，会自动去找它的授权服务器，并把网关注册成客户端。
func (s *Service) Save(ctx context.Context, actor string, c Credential, secret string) (int64, error) {
	var old *Credential
	if c.ID != 0 {
		found, err := store.One[Credential](ctx, s.db, `select `+columns+` from credentials c where c.id = $1`, c.ID)
		if errors.Is(err, store.ErrNone) {
			return 0, store.Problemf(404, "该凭证不存在")
		} else if err != nil {
			return 0, err
		}
		old = &found
		if c.Kind != old.Kind {
			return 0, store.Problemf(400, "凭证类型不可修改，请重新添加")
		}
	}
	for i, h := range c.Hosts {
		c.Hosts[i] = strings.ToLower(HostOf(h))
	}
	c.Hosts = slices.DeleteFunc(c.Hosts, func(h string) bool { return h == "" })
	if c.Name = strings.TrimSpace(c.Name); c.Name == "" || len(c.Hosts) == 0 {
		return 0, store.Problemf(400, "请填写名称和允许的目标主机")
	}
	if bad := slices.IndexFunc(c.Hosts, func(h string) bool { return !okHost(h) }); bad >= 0 {
		return 0, store.Problemf(400, "目标主机%q无效，正确的格式为 api.example.com 或 *.example.com", c.Hosts[bad])
	}
	if c.Settings.Scopes = cleanScopes(c.Settings.Scopes); c.Kind == User && c.Settings.AuthorizeURL == "" && c.Settings.Resource != "" {
		found, got, err := s.discover(ctx, c.Settings)
		if err != nil {
			return 0, err
		}
		c.Settings, secret = found, cmp.Or(got, secret)
	}
	if err := check(c); err != nil {
		return 0, err
	}
	if old != nil && old.HasSecret && secret == "" {
		// 密钥只能写不能读。如果能只改主机、不重填密钥，就等于能把它发到任意地方去看。
		moved := slices.ContainsFunc(c.Hosts, func(h string) bool { return !covers(old.Hosts, h) })
		if moved || c.Settings.TokenURL != old.Settings.TokenURL || c.Settings.RevokeURL != old.Settings.RevokeURL {
			return 0, store.Problemf(400, "新增目标主机或修改授权服务器后，需重新填写密钥")
		}
	}
	if needsSecret := c.Kind == Header || c.Kind == Query || c.Kind == Client; needsSecret && secret == "" && (old == nil || !old.HasSecret) {
		return 0, store.Problemf(400, "请填写密钥")
	}
	if strings.ContainsAny(secret, "\r\n") {
		return 0, store.Problemf(400, "密钥不能包含换行")
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) (err error) {
		action := "修改凭证"
		if old == nil {
			action = "添加凭证"
			c.ID, err = store.Value[int64](ctx, tx, `insert into credentials (name, kind, hosts, config, updated_by) values ($1, $2, $3, $4, $5) returning id`, c.Name, c.Kind, c.Hosts, c.Settings, actor)
		} else {
			_, err = tx.Exec(ctx, `update credentials set name = $2, hosts = $3, config = $4, updated_by = $5, updated_at = now() where id = $1`, c.ID, c.Name, c.Hosts, c.Settings, actor)
		}
		if err != nil {
			return store.Explain(err, fmt.Sprintf("名称%q已被使用", c.Name), "")
		}
		if secret != "" {
			sealed, err := s.db.Seal(store.ForCredential(c.ID), secret)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update credentials set secret = $2 where id = $1`, c.ID, sealed); err != nil {
				return err
			}
		}
		if err := store.Record(ctx, tx, actor, action, c.Name, map[string]any{"kind": c.Kind, "hosts": c.Hosts, "settings": c.Settings, "secretChanged": old != nil && secret != ""}); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.ConfigChanged)
	})
	return c.ID, err
}

// Delete 删掉一份凭证。还有服务在用它的话，删不掉。
func (s *Service) Delete(ctx context.Context, actor string, id int64) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		name, err := store.Value[string](ctx, tx, `delete from credentials where id = $1 returning name`, id)
		if errors.Is(err, store.ErrNone) {
			return store.Problemf(404, "该凭证不存在")
		} else if err != nil {
			return store.Explain(err, "", "无法删除，该凭证正在使用中。请先在上游服务和服务发现中更换凭证")
		}
		if err := store.Record(ctx, tx, actor, "删除凭证", name, nil); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.ConfigChanged)
	})
}

func check(c Credential) error {
	set := c.Settings
	for _, u := range []string{set.AuthorizeURL, set.TokenURL, set.RevokeURL} {
		if u != "" && !okURL(u, set.Internal) {
			return store.Problemf(400, "%s 需使用 https。授权服务器部署在内网时，请勾选「授权服务器部署在内网」", u)
		}
	}
	name := func() error {
		if set.Name == "" || strings.ContainsFunc(set.Name, func(r rune) bool { return r <= ' ' || r >= 0x7f || strings.ContainsRune(`()<>@,;:\"/[]?={}`, r) }) {
			return store.Problemf(400, "请求头或参数的名称无效")
		}
		if slices.Contains([]string{"host", "content-length", "content-type", "transfer-encoding", "connection"}, strings.ToLower(set.Name)) {
			return store.Problemf(400, "凭证不能放在 %s 中", set.Name)
		}
		return nil
	}
	if strings.ContainsAny(set.Prefix, "\r\n") {
		return store.Problemf(400, "前缀不能包含换行")
	}
	if set.Name != "" || c.Kind == Header || c.Kind == Query {
		if err := name(); err != nil {
			return err
		}
	}
	switch c.Kind {
	case Header, Query:
	case JWT:
		if set.Audience == "" {
			return store.Problemf(400, "请填写受众（Audience）")
		}
	case Client, User:
		if set.TokenURL == "" || set.ClientID == "" || c.Kind == User && set.AuthorizeURL == "" {
			return store.Problemf(400, "请填写授权服务器的地址和客户端 ID")
		}
		if !slices.Contains([]string{"", "basic", "post", "none"}, set.AuthStyle) {
			return store.Problemf(400, "客户端认证方式无效")
		}
	default:
		return store.Problemf(400, "凭证类型%q无效", c.Kind)
	}
	return nil
}

func okURL(raw string, internal bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && (internal || ip.IsLoopback() || u.Hostname() == "localhost")
}

// ClientMetadata 是网关作为客户端的注册信息。新的授权服务器直接来读它，不用事先注册。
func (s *Service) ClientMetadata(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	json.NewEncoder(w).Encode(map[string]any{
		"client_id": s.clientID(), "client_name": "MCP Gateway", "client_uri": s.base, "redirect_uris": []string{s.callback()},
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none",
	})
}

func (s *Service) clientID() string { return s.base + "/oauth/client.json" }

// discover 从第三方 MCP server 的地址找到它的授权服务器，填好各项设置。没有客户端编号的话，顺便注册一个。
func (s *Service) discover(ctx context.Context, set Settings) (Settings, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	set.Resource = strings.TrimSuffix(strings.TrimSpace(set.Resource), "/")
	if !okURL(set.Resource, set.Internal) {
		return set, "", store.Problemf(400, "MCP Server 地址无效，正确的格式为 https://example.com/mcp")
	}
	hc := s.client(set.Internal)
	issuer, scopes, err := findAuthServer(ctx, hc, set.Resource)
	if err != nil {
		return set, "", err
	}
	meta, err := auth.GetAuthServerMetadata(ctx, issuer, hc)
	if err != nil || meta == nil {
		return set, "", store.Problemf(400, "获取授权服务器 %s 的元数据失败%s。请手动填写", issuer, because(err))
	}
	set.Issuer, set.AuthorizeURL, set.TokenURL, set.RevokeURL = meta.Issuer, meta.AuthorizationEndpoint, meta.TokenEndpoint, meta.RevocationEndpoint
	set.CheckIssuer = meta.AuthorizationResponseIssParameterSupported
	if len(set.Scopes) == 0 {
		set.Scopes = cleanScopes(scopes)
	}
	methods := meta.TokenEndpointAuthMethodsSupported
	if len(methods) == 0 {
		methods = []string{"client_secret_basic"} // RFC 8414 规定的默认值
	}
	if set.ClientID != "" { // 管理员已经在对方那边注册好了
		set.AuthStyle = cmp.Or(set.AuthStyle, style(methods))
		return set, "", nil
	}
	if meta.ClientIDMetadataDocumentSupported && strings.HasPrefix(s.base, "https://") {
		set.ClientID, set.AuthStyle = s.clientID(), "none"
		return set, "", nil
	}
	if meta.RegistrationEndpoint == "" {
		return set, "", store.Problemf(400, "%s 不支持动态客户端注册。请在第三方平台注册 OAuth 应用，回调地址填写 %s，再手动填写客户端 ID 和密钥", issuer, s.callback())
	}
	res, err := oauthex.RegisterClient(ctx, meta.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
		RedirectURIs: []string{s.callback()}, ClientName: "MCP Gateway", ClientURI: s.base, Scope: strings.Join(set.Scopes, " "),
		GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"},
		TokenEndpointAuthMethod: map[string]string{"basic": "client_secret_basic", "post": "client_secret_post", "none": "none"}[style(methods)],
	}, hc)
	if err != nil {
		return set, "", store.Problemf(400, "动态客户端注册失败%s。请在第三方平台注册 OAuth 应用，回调地址填写 %s", because(err), s.callback())
	}
	set.ClientID = res.ClientID
	switch {
	case res.ClientSecret == "":
		set.AuthStyle = "none"
	case res.TokenEndpointAuthMethod != "":
		set.AuthStyle = style([]string{res.TokenEndpointAuthMethod})
	default:
		set.AuthStyle = style(methods)
	}
	return set, res.ClientSecret, nil
}

func because(err error) string {
	if err == nil {
		return ""
	}
	return "：" + err.Error()
}

func style(methods []string) string {
	switch {
	case slices.Contains(methods, "client_secret_basic"):
		return "basic"
	case slices.Contains(methods, "client_secret_post"):
		return "post"
	}
	return "none"
}

// findAuthServer 先不带令牌访问一次，看它的 401 里指向哪里；没写就去约定的位置找（RFC 9728）。
func findAuthServer(ctx context.Context, hc *http.Client, resource string) (issuer string, scopes []string, err error) {
	u, err := url.Parse(resource)
	if err != nil {
		return "", nil, err
	}
	type place struct {
		metadata, resource string
		told               bool // 对方明确指的位置，不是猜的
	}
	var places []place
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, resource, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := hc.Do(req)
	if err != nil {
		return "", nil, store.Problemf(400, "无法连接 %s：%v", u.Host, err)
	}
	io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	res.Body.Close()
	challenges, _ := oauthex.ParseWWWAuthenticate(res.Header.Values("WWW-Authenticate"))
	for _, c := range challenges {
		if m := c.Params["resource_metadata"]; m != "" {
			places = append(places, place{m, resource, true})
		}
		if v := c.Params["scope"]; v != "" {
			scopes = strings.Fields(v)
		}
	}
	origin := u.Scheme + "://" + u.Host
	places = append(places, place{origin + "/.well-known/oauth-protected-resource" + strings.TrimSuffix(u.Path, "/"), resource, false},
		place{origin + "/.well-known/oauth-protected-resource", origin, false})
	for _, p := range places {
		meta, err := oauthex.GetProtectedResourceMetadata(ctx, p.metadata, p.resource, hc)
		if err != nil && p.told {
			return "", nil, store.Problemf(400, "读取 %s 的授权元数据 %s 失败：%v。请手动填写", u.Host, p.metadata, err)
		} else if err != nil || meta == nil {
			continue
		}
		if len(meta.AuthorizationServers) == 0 {
			return "", nil, store.Problemf(400, "未找到 %s 的授权服务器，请手动填写", u.Host)
		}
		if scopes == nil {
			scopes = meta.ScopesSupported
		}
		return meta.AuthorizationServers[0], scopes, nil
	}
	if res.StatusCode != http.StatusUnauthorized {
		return "", nil, store.Problemf(400, "%s 无需授权（HTTP %s），不用添加该类型的凭证", u.Host, fmt.Sprint(res.StatusCode))
	}
	return origin, scopes, nil // 2025-03-26 版规范：授权服务器就在同一个站点上
}
