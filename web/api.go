package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mcp-gateway/control"
	"mcp-gateway/credential"
	"mcp-gateway/discovery"
	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/store"
)

type (
	none = struct{}
	user = identity.User
)

func (c *console) api(mux *http.ServeMux) {
	id := func(r *http.Request) int64 {
		n, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		return n
	}
	number := func(r *http.Request) int {
		n, _ := strconv.Atoi(r.PathValue("number"))
		return n
	}

	// 自己的东西，登录了就能用。
	mux.Handle("GET /api/me", api(c, everyone, c.me))
	mux.Handle("POST /api/me/password", api(c, everyone, func(ctx context.Context, u *user, _ *http.Request, in struct{ Old, New string }) (any, error) {
		return nil, c.Identity.ChangePassword(ctx, u, in.Old, in.New)
	}))
	mux.Handle("GET /api/mine", api(c, everyone, c.mine))
	mux.Handle("POST /api/tokens", api(c, everyone, func(ctx context.Context, u *user, _ *http.Request, in struct {
		Name    string
		Servers []string
		Days    int
	}) (any, error) {
		token, err := c.Identity.CreateToken(ctx, u, in.Name, in.Servers, in.Days)
		return map[string]string{"token": token}, err
	}))
	mux.Handle("DELETE /api/tokens/{id}", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Identity.RevokeToken(ctx, u, id(r))
	}))
	mux.Handle("DELETE /api/connections/{id}", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Credentials.Disconnect(ctx, u.Name, u.ID, id(r))
	}))

	// 注册过的智能体。
	mux.Handle("GET /api/agents", api(c, viewer, func(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) {
		return c.Identity.Agents(ctx)
	}))
	mux.Handle("POST /api/agents", api(c, admin, func(ctx context.Context, u *user, _ *http.Request, in identity.AgentInput) (any, error) {
		secret, err := c.Identity.SaveAgent(ctx, u.Name, true, in)
		return map[string]string{"secret": secret}, err
	}))
	mux.Handle("PUT /api/agents/{id}", api(c, admin, func(ctx context.Context, u *user, r *http.Request, in identity.AgentInput) (any, error) {
		in.ID = r.PathValue("id")
		secret, err := c.Identity.SaveAgent(ctx, u.Name, false, in)
		return map[string]string{"secret": secret}, err
	}))
	mux.Handle("POST /api/agents/{id}/secret", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		secret, err := c.Identity.RotateSecret(ctx, u, r.PathValue("id"))
		return map[string]string{"secret": secret}, err
	}))
	mux.Handle("DELETE /api/agents/{id}", api(c, admin, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Identity.DeleteAgent(ctx, u.Name, r.PathValue("id"))
	}))

	mux.Handle("GET /api/overview", api(c, viewer, c.overview))
	mux.Handle("GET /api/stats", api(c, viewer, c.stats))

	// 服务。
	mux.Handle("GET /api/sources", api(c, viewer, func(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) {
		return c.Control.Sources(ctx)
	}))
	mux.Handle("POST /api/sources/preview", api(c, everyone, func(ctx context.Context, u *user, _ *http.Request, in control.SourceInput) (any, error) {
		return c.Control.Preview(ctx, u, in)
	}))
	save := func(ctx context.Context, u *user, r *http.Request, in control.SourceInput) (any, error) {
		in.ID = id(r)
		n, err := c.Control.SaveSource(ctx, u, in)
		return map[string]int64{"id": n}, err
	}
	mux.Handle("POST /api/sources", api(c, everyone, save))
	mux.Handle("PUT /api/sources/{id}", api(c, everyone, save))
	mux.Handle("DELETE /api/sources/{id}", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Control.DeleteSource(ctx, u, id(r))
	}))
	mux.Handle("POST /api/sources/{id}/check", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		n, err := c.Control.CheckSource(ctx, u, id(r))
		return map[string]int{"changes": n}, err
	}))

	// 服务发现。
	mux.Handle("GET /api/discoveries", api(c, viewer, func(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) {
		return c.Control.Discoveries(ctx)
	}))
	saveDiscovery := func(ctx context.Context, u *user, r *http.Request, in control.DiscoveryInput) (any, error) {
		in.ID = id(r)
		n, token, err := c.Control.SaveDiscovery(ctx, u, in)
		return map[string]any{"id": n, "token": token}, err
	}
	mux.Handle("POST /api/discoveries", api(c, admin, saveDiscovery))
	mux.Handle("PUT /api/discoveries/{id}", api(c, admin, saveDiscovery))
	mux.Handle("DELETE /api/discoveries/{id}", api(c, admin, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Control.DeleteDiscovery(ctx, u, id(r))
	}))
	mux.Handle("POST /api/discoveries/{id}/check", api(c, admin, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return c.Control.CheckDiscovery(ctx, u, id(r))
	}))
	mux.Handle("POST /api/discoveries/{id}/token", api(c, admin, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		token, err := c.Control.RotateToken(ctx, u, id(r))
		return map[string]string{"token": token}, err
	}))
	mux.Handle("GET /api/found", api(c, viewer, func(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) {
		return c.Control.Found(ctx)
	}))
	mux.Handle("POST /api/found", api(c, everyone, func(ctx context.Context, u *user, _ *http.Request, in struct {
		IDs    []int64
		Action string
	}) (any, error) {
		failed, err := c.Control.HandleFound(ctx, u, in.IDs, in.Action)
		return map[string]any{"failed": failed}, err
	}))
	mux.HandleFunc("POST /api/register", c.register)

	// 工具和审核。
	mux.Handle("GET /api/tools", api(c, viewer, func(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) { return c.Control.Tools(ctx) }))
	mux.Handle("GET /api/tools/{id}", api(c, viewer, func(ctx context.Context, _ *user, r *http.Request, _ none) (any, error) {
		return c.Control.Tool(ctx, id(r))
	}))
	mux.Handle("PUT /api/tools/{id}", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, in struct {
		Description string
		Write       bool
	}) (any, error) {
		return nil, c.Control.EditTool(ctx, u, id(r), in.Description, in.Write)
	}))
	mux.Handle("GET /api/review", api(c, viewer, func(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) {
		return c.Control.Pending(ctx)
	}))
	mux.Handle("POST /api/review", api(c, everyone, func(ctx context.Context, u *user, _ *http.Request, in []control.Decision) (any, error) {
		// 一次批很多个时，有的不行不影响其他的。
		type failure struct {
			Revision int64  `json:"revision"`
			Error    string `json:"error"`
		}
		failed := []failure{}
		for _, d := range in {
			if err := c.Control.Review(ctx, u, d); err != nil {
				if len(in) == 1 {
					return nil, err
				}
				_, body := explain(err)
				failed = append(failed, failure{d.Revision, body["error"].(string)})
			}
		}
		return map[string]any{"failed": failed}, nil
	}))

	// MCP Server 和发布。
	mux.Handle("GET /api/servers", api(c, viewer, func(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) {
		return c.Control.Servers(ctx)
	}))
	mux.Handle("GET /api/servers/{id}", api(c, viewer, func(ctx context.Context, _ *user, r *http.Request, _ none) (any, error) {
		return c.Control.Server(ctx, id(r))
	}))
	saveServer := func(ctx context.Context, u *user, r *http.Request, in control.Server) (any, error) {
		in.ID = id(r)
		n, err := c.Control.SaveServer(ctx, u, in)
		return map[string]int64{"id": n}, err
	}
	mux.Handle("POST /api/servers", api(c, everyone, saveServer))
	mux.Handle("PUT /api/servers/{id}", api(c, everyone, saveServer))
	mux.Handle("PUT /api/servers/{id}/tools", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, in []control.ServerTool) (any, error) {
		return nil, c.Control.SetTools(ctx, u, id(r), in)
	}))
	mux.Handle("DELETE /api/servers/{id}", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Control.DeleteServer(ctx, u, id(r))
	}))
	mux.Handle("GET /api/unpublished", api(c, viewer, func(ctx context.Context, u *user, _ *http.Request, _ none) (any, error) {
		return c.Control.Unpublished(ctx, u)
	}))
	mux.Handle("GET /api/servers/{id}/plan", api(c, viewer, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return c.Control.Plan(ctx, u, id(r))
	}))
	mux.Handle("POST /api/servers/{id}/publish", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, in struct{ Hash, Note string }) (any, error) {
		n, err := c.Control.Publish(ctx, u, id(r), in.Hash, in.Note)
		return map[string]int{"number": n}, err
	}))
	mux.Handle("POST /api/servers/{id}/offline", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Control.Offline(ctx, u, id(r))
	}))
	mux.Handle("GET /api/servers/{id}/versions", api(c, viewer, func(ctx context.Context, _ *user, r *http.Request, _ none) (any, error) {
		return c.Control.Versions(ctx, id(r))
	}))
	mux.Handle("GET /api/servers/{id}/versions/{number}/changes", api(c, viewer, func(ctx context.Context, _ *user, r *http.Request, _ none) (any, error) {
		return c.Control.CompareVersion(ctx, id(r), number(r))
	}))
	mux.Handle("POST /api/servers/{id}/versions/{number}/activate", api(c, everyone, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Control.Rollback(ctx, u, id(r), number(r))
	}))
	mux.Handle("GET /api/rollouts", api(c, viewer, func(ctx context.Context, _ *user, r *http.Request, _ none) (any, error) {
		return c.Control.Rollouts(ctx, before(r))
	}))

	// 授权策略。
	mux.Handle("GET /api/policies", api(c, viewer, func(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) {
		return c.Identity.Policies(ctx)
	}))
	mux.Handle("POST /api/policies", api(c, admin, func(ctx context.Context, u *user, _ *http.Request, in identity.Policy) (any, error) {
		n, err := c.Identity.AddPolicy(ctx, u.Name, in)
		return map[string]int64{"id": n}, err
	}))
	mux.Handle("DELETE /api/policies/{id}", api(c, admin, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Identity.DeletePolicy(ctx, u.Name, id(r))
	}))
	mux.Handle("POST /api/policies/test", api(c, viewer, c.testPolicies))

	// 凭证。
	mux.Handle("GET /api/credentials", api(c, viewer, func(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) {
		return c.Credentials.List(ctx)
	}))
	saveCredential := func(ctx context.Context, u *user, r *http.Request, in struct {
		credential.Credential
		Secret string `json:"secret"`
	}) (any, error) {
		in.ID = id(r)
		n, err := c.Credentials.Save(ctx, u.Name, in.Credential, in.Secret)
		return map[string]int64{"id": n}, err
	}
	mux.Handle("POST /api/credentials", api(c, admin, saveCredential))
	mux.Handle("PUT /api/credentials/{id}", api(c, admin, saveCredential))
	mux.Handle("DELETE /api/credentials/{id}", api(c, admin, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Credentials.Delete(ctx, u.Name, id(r))
	}))
	mux.Handle("POST /api/keys", api(c, admin, func(ctx context.Context, u *user, _ *http.Request, _ none) (any, error) {
		return nil, c.Credentials.RotateKey(ctx, u.Name, true)
	}))

	// 用户。
	mux.Handle("GET /api/users", api(c, admin, func(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) { return c.Identity.Users(ctx) }))
	mux.Handle("POST /api/users", api(c, admin, func(ctx context.Context, u *user, _ *http.Request, in struct {
		Name, Password string
		Roles          []string
	}) (any, error) {
		n, err := c.Identity.CreateLocal(ctx, u.Name, in.Name, in.Password, in.Roles)
		return map[string]int64{"id": n}, err
	}))
	mux.Handle("PUT /api/users/{id}", api(c, admin, func(ctx context.Context, u *user, r *http.Request, in struct {
		Roles    []string
		Disabled bool
	}) (any, error) {
		return nil, c.Identity.Update(ctx, u, id(r), in.Roles, in.Disabled)
	}))
	mux.Handle("POST /api/users/{id}/approve", api(c, admin, func(ctx context.Context, u *user, r *http.Request, in struct{ Roles []string }) (any, error) {
		return nil, c.Identity.Approve(ctx, u.Name, id(r), in.Roles)
	}))
	mux.Handle("POST /api/users/{id}/reject", api(c, admin, func(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
		return nil, c.Identity.Reject(ctx, u.Name, id(r))
	}))
	mux.Handle("POST /api/users/{id}/password", api(c, admin, func(ctx context.Context, u *user, r *http.Request, in struct{ Password string }) (any, error) {
		return nil, c.Identity.SetPassword(ctx, u.Name, id(r), in.Password)
	}))

	// 记录。
	mux.Handle("GET /api/calls", api(c, everyone, c.calls))
	mux.Handle("GET /api/calls/trend", api(c, everyone, c.callTrend))
	mux.Handle("GET /api/changes", api(c, viewer, c.changes))
}

func (c *console) me(ctx context.Context, u *user, _ *http.Request, _ none) (any, error) {
	view, err := c.allowed(ctx, u, viewer)
	return map[string]any{
		"user": u, "can": map[string]bool{"view": view, "edit": u.Is(identity.Editor), "admin": u.Is()},
		"baseURL": c.BaseURL, "discover": gateway.DiscoverSlug, "protocols": c.Protocols, "finders": c.Finders, "twoPerson": c.Control.TwoPerson,
		"company": c.Identity.HasOIDC(), "maskTypes": gateway.MaskTypes, "mask": gateway.DefaultMask(), "callback": c.BaseURL + "/connect/callback",
	}, err
}

// register 处理服务的上报。来的是程序，不是登录了的人，所以认令牌，不认会话。
func (c *console) register(w http.ResponseWriter, r *http.Request) {
	out, err := func() (*control.Reported, error) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			return nil, store.Problemf(401, "请在请求头 Authorization 中提供注册令牌")
		}
		var in discovery.Entry
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			return nil, store.Problemf(400, "请求体无效：%v", err)
		}
		return c.Control.Report(r.Context(), strings.TrimSpace(token), in)
	}()
	if err != nil {
		status, body := explain(err)
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, 200, out)
}

// mine 是一个人自己的情况：能用哪些工具，有哪些令牌，授权过哪些第三方服务。
func (c *console) mine(ctx context.Context, u *user, _ *http.Request, _ none) (any, error) {
	type toolInfo struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Write       bool   `json:"write"`
	}
	type serverInfo struct {
		Slug  string     `json:"slug"`
		URL   string     `json:"url"`
		Tools []toolInfo `json:"tools"`
	}
	servers := []serverInfo{}
	for _, s := range c.Gateway.Visible(gateway.Caller{ID: u.ID, User: u.Name, Roles: u.All()}) {
		v := serverInfo{Slug: s.Slug, URL: c.BaseURL + "/" + s.Slug + "/mcp"}
		for _, t := range s.Tools {
			v.Tools = append(v.Tools, toolInfo{t.Name, t.Description, t.Write})
		}
		servers = append(servers, v)
	}
	tokens, err := c.Identity.Tokens(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	connections, err := c.Credentials.Connections(ctx, u.ID)
	return map[string]any{"servers": servers, "tokens": tokens, "connections": connections}, err
}

// overview 是菜单和概览上的几个数，页面开着时每半分钟取一次，所以不查调用日志。
func (c *console) overview(ctx context.Context, _ *user, _ *http.Request, _ none) (any, error) {
	counts, err := store.One[struct {
		Sources     int `json:"sources"`
		Broken      int `json:"broken"`
		Found       int `json:"found"` // 服务发现找到的，待添加
		Pending     int `json:"pending"`
		Tools       int `json:"tools"`
		Policies    int `json:"policies"`
		Users       int `json:"users"`
		SignUps     int `json:"signUps"` // 待审核的注册申请
		Connections int `json:"connections"`
	}](ctx, c.DB, `select (select count(*) from sources) as sources, (select count(*) from sources where failures > 0) as broken, (select count(*) from found where state = 'new') as found,
		(select count(*) from revisions r join tools t on t.id = r.tool_id where r.status = 'pending' and t.removed_at is null) as pending,
		(select count(*) from tools where live_id is not null and removed_at is null) as tools,
		(select count(*) from policies) as policies, (select count(*) from users where not disabled) as users, (select count(*) from users where pending) as sign_ups, (select count(*) from connections) as connections`)
	if err != nil {
		return nil, err
	}
	servers, err := c.Control.Servers(ctx)
	if err != nil {
		return nil, err
	}
	live, changed := 0, []string{}
	for _, v := range servers {
		if v.Live > 0 {
			live++
		}
		if v.Changed {
			changed = append(changed, v.Slug)
		}
	}
	version, err := store.Value[string](ctx, c.DB, `select coalesce(max(id), 0)::text from rollouts`)
	if err != nil {
		return nil, err
	}
	paused := c.Gateway.Paused()
	if len(paused) > 0 { // 网关按“服务编号 接口”记，换成名称才看得懂
		sources, err := store.All[struct{ ID, Name string }](ctx, c.DB, `select id::text, name from sources`)
		if err != nil {
			return nil, err
		}
		for i, p := range paused {
			id, key, _ := strings.Cut(p, " ")
			for _, s := range sources {
				if s.ID == id {
					paused[i] = s.Name + " " + key
				}
			}
		}
	}
	return map[string]any{"counts": counts, "servers": len(servers), "live": live, "changed": changed, "behind": c.Gateway.Version() != version, "paused": paused}, nil
}

// testPolicies 试算一个人能用哪些工具，以及是哪条规则定的。
func (c *console) testPolicies(ctx context.Context, _ *user, _ *http.Request, in struct{ User, Agent string }) (any, error) {
	caller, err := c.Identity.CallerFor(ctx, in.User, in.Agent)
	if err != nil {
		return nil, err
	}
	rules, err := c.Identity.Policies(ctx)
	if err != nil {
		return nil, err
	}
	type verdict struct {
		Server  string `json:"server"`
		Tool    string `json:"tool"`
		Write   bool   `json:"write"`
		Allowed bool   `json:"allowed"`
		Rule    *int64 `json:"rule"`
	}
	out := []verdict{}
	for _, s := range c.Gateway.Servers() {
		for _, t := range s.Tools {
			v := verdict{Server: s.Slug, Tool: t.Name, Write: t.Write}
			ok, by := identity.Decide(rules, caller, s.Slug, t.Name, t.Write)
			if v.Allowed = ok; by != nil {
				v.Rule = &by.ID
			}
			out = append(out, v)
		}
	}
	return map[string]any{"roles": caller.Roles, "tools": out}, nil
}

// changes 查审计日志，每次100条。
func (c *console) changes(ctx context.Context, _ *user, r *http.Request, _ none) (any, error) {
	return store.All[struct {
		ID     int64           `json:"id"`
		At     time.Time       `json:"at"`
		Actor  string          `json:"actor"`
		Action string          `json:"action"`
		Target string          `json:"target"`
		Detail json.RawMessage `json:"detail"`
	}](ctx, c.DB, `select id, at, actor, action, target, detail from changes where ($1 = 0 or id < $1) order by id desc limit 100`, before(r))
}

// before 是翻页的位置：只要比它更早的。0 表示从最新的开始。
func before(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	return n
}
