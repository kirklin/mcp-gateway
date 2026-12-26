package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"mcp-gateway/control"
	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/internal/demo"
	"mcp-gateway/protocol/egress"
	"mcp-gateway/store"
	"mcp-gateway/store/storetest"
)

func TestMain(m *testing.M) {
	if os.Getenv("VERBOSE") == "" { // 数据库断开的测试会打很多日志
		slog.SetDefault(slog.New(slog.DiscardHandler))
	}
	storetest.Main(m)
}

const adminPassword = "admin password 1"

var admin = &identity.User{Name: "admin", Roles: []string{identity.Admin}}

func freeAddr(t testing.TB) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// node 是一个跑着的网关进程，在测试里跑成协程。
type node struct {
	*app
	stop func() error // 和收到退出信号一样，等它收完尾
}

func launch(t testing.TB, dsn, base, role string, change func(*config)) *node {
	t.Helper()
	cfg := config{DatabaseURL: dsn, BaseURL: base, Secrets: [][]byte{bytes.Repeat([]byte{7}, 32)}, Addr: freeAddr(t), OpsAddr: freeAddr(t), Role: role, AdminPassword: adminPassword}
	if base == "" {
		cfg.BaseURL = "http://" + cfg.Addr
	}
	if change != nil {
		change(&cfg)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a, err := newApp(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.run(ctx) }()
	n := &node{a, sync.OnceValue(func() error { cancel(); return <-done })}
	t.Cleanup(func() { n.stop() })
	return n
}

// until 等到 f 成立。
func until(t testing.TB, what string, f func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("等了 10 秒，还没有：%s", what)
}

func (n *node) seeded(t testing.TB, backend string) {
	t.Helper()
	until(t, "建好管理员", func() bool {
		some, err := store.Value[bool](t.Context(), n.db, `select exists (select 1 from users)`)
		return err == nil && some
	})
	if err := n.seed(t.Context(), backend); err != nil {
		t.Fatal(err)
	}
}

// publish 改掉某个工具在 server 里的设置，然后发布。
func (n *node) publish(t testing.TB, tool string, change func(*control.ServerTool)) {
	t.Helper()
	d, err := n.control.Server(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	var tools []control.ServerTool
	for _, it := range d.Items {
		if it.Name == tool {
			change(&it.ServerTool)
		}
		tools = append(tools, it.ServerTool)
	}
	if err := n.control.SetTools(t.Context(), admin, 1, tools); err != nil {
		t.Fatal(err)
	}
	plan, err := n.control.Plan(t.Context(), admin, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.control.Publish(t.Context(), admin, 1, plan.Hash, ""); err != nil {
		t.Fatal(err)
	}
}

// person 是一个用浏览器的人。
type person struct {
	*http.Client
	t    testing.TB
	base string
}

func signIn(t testing.TB, base, name, password string) *person {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	p := &person{&http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, t, base}
	if res, body := p.submit("/login", url.Values{"name": {name}, "password": {password}}); res.StatusCode != 303 {
		t.Fatalf("登录不了：%d %s", res.StatusCode, body)
	}
	return p
}

func (p *person) do(method, path, kind, body string) (*http.Response, string) {
	p.t.Helper()
	req, _ := http.NewRequest(method, p.base+path, strings.NewReader(body))
	req.Header.Set("Content-Type", kind)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	res, err := p.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res, string(raw)
}

func (p *person) submit(path string, v url.Values) (*http.Response, string) {
	p.t.Helper()
	return p.do("POST", path, "application/x-www-form-urlencoded", v.Encode())
}

func (p *person) api(method, path, body string, out any) {
	p.t.Helper()
	res, text := p.do(method, "/api"+path, "application/json", body)
	if res.StatusCode != 200 {
		p.t.Fatalf("%s %s：%d %s", method, path, res.StatusCode, text)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(text), out); err != nil {
			p.t.Fatal(err)
		}
	}
}

// token 在“我的”页面里新建一个个人令牌。
func (p *person) token() string {
	p.t.Helper()
	var out struct{ Token string }
	p.api("POST", "/tokens", `{"name":"脚本","days":1}`, &out)
	return out.Token
}

var sealedRequest = regexp.MustCompile(`name="request" value="([^"]+)"`)

// authorize 打开客户端给的登录地址，点同意，返回带回给客户端的东西。
func (p *person) authorize(_ context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
	_, page := p.do("GET", strings.TrimPrefix(args.URL, p.base), "", "")
	m := sealedRequest.FindStringSubmatch(page)
	if m == nil {
		return nil, errors.New("不是同意页：" + page)
	}
	res, _ := p.submit("/oauth/authorize", url.Values{"request": {m[1]}, "answer": {"yes"}})
	back, err := url.Parse(strings.TrimPrefix(res.Header.Get("Refresh"), "0;url="))
	if err != nil {
		return nil, err
	}
	q := back.Query()
	return &auth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}, nil
}

// raw 直接按协议发一个 tools/call，返回状态码和回答。
func raw(t *testing.T, addr, token, tool, args string) (int, string) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `,"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	req, _ := http.NewRequest("POST", "http://"+addr+"/orders/mcp", strings.NewReader(body))
	for k, v := range map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Authorization": "Bearer " + token, "MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": tool} {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

func get(t *testing.T, link string) (int, string) {
	t.Helper()
	res, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

// TestEndToEnd 按正式部署的样子跑：一个管理端，两个数据面副本，前面一个按路径转发的入口。
// 客户端用官方 SDK，从零开始登录，一路走到用户在网页上确认写操作。
func TestEndToEnd(t *testing.T) {
	t.Parallel()
	dsn := storetest.NewDSN(t)
	backend := httptest.NewServer(demo.New())
	t.Cleanup(backend.Close)
	front := httptest.NewUnstartedServer(nil)
	base := "http://" + front.Listener.Addr().String()
	manage, one, two := launch(t, dsn, base, "control", nil), launch(t, dsn, base, "data", nil), launch(t, dsn, base, "data", nil)
	to := func(n *node) http.Handler {
		u, _ := url.Parse("http://" + n.Addr)
		return httputil.NewSingleHostReverseProxy(u)
	}
	turn := make(chan http.Handler, 2) // 两个副本轮着来
	turn <- to(one)
	turn <- to(two)
	front.Config.Handler = route("all", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := <-turn
		turn <- h
		h.ServeHTTP(w, r)
	}), to(manage))
	front.Start()
	t.Cleanup(front.Close)

	manage.seeded(t, backend.URL)
	everywhere := func(version string) {
		t.Helper()
		until(t, "两个副本都换上 "+version, func() bool { return one.gateway.Version() == version && two.gateway.Version() == version })
	}
	everywhere("1")
	boss := signIn(t, base, "admin", adminPassword)
	boss.api("POST", "/users", `{"name":"vic","password":"vic password 1","roles":[]}`, nil)
	vic := signIn(t, base, "vic", "vic password 1")

	// 一个支持最新协议的客户端，第一次连上来，什么都没有。
	logins, asked, opened := 0, 0, 0
	oauth, err := auth.NewAuthorizationCodeHandler(&auth.AuthorizationCodeHandlerConfig{
		DynamicClientRegistrationConfig: &auth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{ClientName: "测试客户端", RedirectURIs: []string{"http://127.0.0.1:3118/callback"}}},
		RedirectURL:                     "http://127.0.0.1:3118/callback",
		AuthorizationCodeFetcher: func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
			logins++
			return vic.authorize(ctx, args)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}, URL: &mcp.URLElicitationCapabilities{}}},
		ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			if r.Params.Mode != "url" {
				asked++
				return &mcp.ElicitResult{Action: "accept"}, nil
			}
			opened++
			path := strings.TrimPrefix(r.Params.URL, base)
			if res, body := vic.do("GET", path, "", ""); res.StatusCode != 200 || !strings.Contains(body, "A1003") {
				t.Errorf("确认页上要能看到参数：%d %s", res.StatusCode, body)
			}
			if res, _ := boss.submit(path, url.Values{"answer": {"yes"}}); res.StatusCode != 403 {
				t.Errorf("管理员也不能替别人点确认：%d", res.StatusCode)
			}
			if res, body := vic.submit(path, url.Values{"answer": {"yes"}}); res.StatusCode != 200 {
				t.Errorf("%d %s", res.StatusCode, body)
			}
			return &mcp.ElicitResult{Action: "accept"}, nil
		},
	})
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: base + "/orders/mcp", OAuthHandler: oauth, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if got := session.InitializeResult().ProtocolVersion; got != "2026-07-28" || logins != 1 {
		t.Errorf("协议 %s，登录了 %d 次", got, logins)
	}
	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	if slices.Sort(names); strings.Join(names, " ") != "getOrder refundOrder searchOrders" {
		t.Errorf("%v", names)
	}
	call := func(tool string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := call("getOrder", map[string]any{"id": "A1002", "_fields": []string{"status"}}); res.IsError || res.Content[0].(*mcp.TextContent).Text != `{"status":"paid"}` {
		t.Errorf("%+v", res.Content[0])
	}
	if res := call("refundOrder", map[string]any{"id": "A1002", "body": map[string]any{"amountCents": 100}}); res.IsError || asked != 1 {
		t.Errorf("写操作要先问用户：asked=%d %+v", asked, res.Content[0])
	}

	// 改成在网页上确认，发布，两个副本自己换上。
	manage.publish(t, "refundOrder", func(s *control.ServerTool) { s.Confirm = gateway.ConfirmPage })
	everywhere("2")
	if res := call("refundOrder", map[string]any{"id": "A1003", "body": map[string]any{"amountCents": 200}}); res.IsError || opened != 1 || asked != 1 {
		t.Errorf("要打开网页确认：opened=%d asked=%d %+v", opened, asked, res.Content[0])
	}
	_, order := get(t, backend.URL+"/orders/A1003")
	if !strings.Contains(order, `"refundedCents":200`) {
		t.Errorf("应该正好退一次：%s", order)
	}

	// 回滚到第一个版本，又变回在客户端里问。
	boss.api("POST", "/servers/1/versions/1/activate", "", nil)
	everywhere("3")
	if res := call("refundOrder", map[string]any{"id": "A1002", "body": map[string]any{"amountCents": 100}}); res.IsError || opened != 1 || asked != 2 {
		t.Errorf("回滚之后：opened=%d asked=%d %+v", opened, asked, res.Content[0])
	}

	// 调用日志要写明是谁、用什么客户端、用的哪个版本、结果怎样。
	var calls []struct {
		User, Agent, Tool, Outcome string
		Version                    int
	}
	until(t, "写好调用日志", func() bool {
		vic.api("GET", "/calls?tool=refundOrder", "", &calls)
		return len(calls) >= 6
	})
	outcomes := []string{}
	for _, c := range calls {
		outcomes = append(outcomes, fmt.Sprint(c.Outcome, c.Version))
		if c.User != "vic" || c.Agent != "测试客户端" {
			t.Errorf("%+v", c)
		}
	}
	if slices.Sort(outcomes); strings.Join(outcomes, " ") != "asked1 asked1 asked2 ok1 ok1 ok2" {
		t.Errorf("%v", outcomes)
	}
	total := ""
	for _, n := range []*node{one, two} {
		_, text := get(t, "http://"+n.OpsAddr+"/metrics")
		total += text
	}
	if !strings.Contains(total, `mcp_calls_total{server="orders",tool="refundOrder",outcome="ok"}`) || !strings.Contains(total, `mcp_release_info{version="3"} 1`) {
		t.Errorf("%s", total)
	}
	checkAlerts(t, total)

	// 撤销令牌，两个副本都要马上不认。
	secret := vic.token()
	for _, n := range []*node{one, two} {
		if status, body := raw(t, n.Addr, secret, "getOrder", `{"id":"A1002"}`); status != 200 || strings.Contains(body, `"isError":true`) {
			t.Fatalf("%d %s", status, body)
		}
	}
	var mine struct {
		Tokens []struct {
			ID         int64
			Name, Kind string
		}
	}
	vic.api("GET", "/mine", "", &mine)
	for _, k := range mine.Tokens {
		if k.Name == "脚本" {
			vic.api("DELETE", "/tokens/"+json.Number(jsonText(k.ID)).String(), "", nil)
		}
	}
	for _, n := range []*node{one, two} {
		until(t, "不认撤销了的令牌", func() bool { status, _ := raw(t, n.Addr, secret, "getOrder", `{"id":"A1002"}`); return status == 401 })
	}

	// 停用这个人，他的客户端也马上不能用。
	boss.api("PUT", "/users/2", `{"roles":[],"disabled":true}`, nil)
	until(t, "停用后不能再调用", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "getOrder", Arguments: map[string]any{"id": "A1002"}})
		return err != nil
	})

	// 两种角色各管各的。
	if status, _ := get(t, "http://"+one.Addr+"/login"); status != 404 {
		t.Errorf("数据面不该有登录页：%d", status)
	}
	if status, _ := raw(t, manage.Addr, secret, "getOrder", `{}`); status != 404 {
		t.Errorf("管理端不该处理 agent 的请求：%d", status)
	}
}

// TestRelay 用户交给甲，甲交给乙，乙再去调用工具。每一步的令牌只能给下一步用，记录里写全经过了谁。
func TestRelay(t *testing.T) {
	t.Parallel()
	backend := httptest.NewServer(demo.New())
	t.Cleanup(backend.Close)
	n := launch(t, storetest.NewDSN(t), "", "all", nil)
	n.seeded(t, backend.URL)
	until(t, "换上第一个版本", func() bool { return n.gateway.Version() == "1" })
	boss := signIn(t, n.BaseURL, "admin", adminPassword)

	const back = "https://planner.example.com/callback"
	var planner, helper struct{ Secret string }
	boss.api("POST", "/agents", `{"id":"planner","redirectUris":["`+back+`"]}`, &planner)
	boss.api("POST", "/agents", `{"id":"helper"}`, &helper)
	token := func(id, secret string, form url.Values) (string, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", n.BaseURL+"/oauth/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(id, secret)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct {
			Token string `json:"access_token"`
			Error string
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.Token, out.Error
	}
	swap := func(id, secret, from, to string) (string, string) {
		t.Helper()
		return token(id, secret, url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "subject_token": {from}, "subject_token_type": {"urn:ietf:params:oauth:token-type:access_token"}, "resource": {to}})
	}

	sum := sha256.Sum256([]byte(strings.Repeat("v", 43)))
	answer, err := boss.authorize(t.Context(), &auth.AuthorizationArgs{URL: n.BaseURL + "/oauth/authorize?" + url.Values{"response_type": {"code"}, "client_id": {"planner"}, "redirect_uri": {back}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}.Encode()})
	if err != nil {
		t.Fatal(err)
	}
	login, why := token("planner", planner.Secret, url.Values{"grant_type": {"authorization_code"}, "code": {answer.Code}, "redirect_uri": {back}, "code_verifier": {strings.Repeat("v", 43)}})
	handed, why2 := swap("planner", planner.Secret, login, n.BaseURL+"/agents/helper")
	call, why3 := swap("helper", helper.Secret, handed, n.BaseURL+"/orders/mcp")
	if call == "" {
		t.Fatal(why, why2, why3)
	}
	for name, token := range map[string]string{"用户给甲的": login, "甲给乙的": handed} {
		if status, _ := raw(t, n.Addr, token, "getOrder", `{"id":"A1002"}`); status != 401 {
			t.Errorf("%s令牌不能用来调用工具：%d", name, status)
		}
	}
	if _, why := swap("planner", planner.Secret, handed, n.BaseURL+"/orders/mcp"); why != "invalid_grant" {
		t.Errorf("写给乙的令牌，甲不能拿去换：%s", why)
	}
	if status, body := raw(t, n.Addr, call, "getOrder", `{"id":"A1002"}`); status != 200 || strings.Contains(body, `"isError":true`) {
		t.Fatalf("%d %s", status, body)
	}

	var calls []struct {
		User, Agent string
		Via         []string
	}
	until(t, "写好调用日志", func() bool { boss.api("GET", "/calls?agent=@planner", "", &calls); return len(calls) == 1 })
	if c := calls[0]; c.User != "admin" || c.Agent != "@helper" || !slices.Equal(c.Via, []string{"@planner"}) {
		t.Errorf("%+v", c)
	}

	// 乙独立运行：先要有规则允许它，要用户确认的还是不能用。
	own, _ := token("helper", helper.Secret, url.Values{"grant_type": {"client_credentials"}, "resource": {n.BaseURL + "/orders/mcp"}})
	if _, body := raw(t, n.Addr, own, "getOrder", `{"id":"A1002"}`); !strings.Contains(body, "unknown tool") {
		t.Errorf("「所有用户」不包括独立运行的智能体：%s", body)
	}
	boss.api("POST", "/policies", `{"subject":"agent","agent":"@helper","server":"orders","access":"all","effect":"allow"}`, nil)
	until(t, "规则生效", func() bool {
		_, body := raw(t, n.Addr, own, "getOrder", `{"id":"A1002"}`)
		return strings.Contains(body, "A1002")
	})
	if _, body := raw(t, n.Addr, own, "refundOrder", `{"id":"A1002","body":{"amountCents":1}}`); !strings.Contains(body, "不支持以机器身份调用") {
		t.Errorf("%s", body)
	}

	// 停用甲，经过它的令牌马上失效。
	boss.api("PUT", "/agents/planner", `{"redirectUris":["`+back+`"],"disabled":true}`, nil)
	until(t, "停用后不能再用", func() bool { status, _ := raw(t, n.Addr, call, "getOrder", `{"id":"A1002"}`); return status == 401 })
	if status, _ := raw(t, n.Addr, own, "getOrder", `{"id":"A1002"}`); status != 200 {
		t.Errorf("没经过甲的不受影响：%d", status)
	}
}

// TestAutoDiscovery 从服务目录开始，到智能体能调用为止。中间只有审核和发布需要人来做。
func TestAutoDiscovery(t *testing.T) {
	t.Parallel()
	backend := httptest.NewServer(demo.New())
	defer backend.Close()
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"services": [{"name": "orders", "protocol": "http", "url": "%s/openapi.yaml", "options": {"baseURL": "%[1]s"}}]}`, backend.URL)
	}))
	defer catalog.Close()
	n := launch(t, storetest.NewDSN(t), "", "", nil)
	until(t, "建好管理员", func() bool {
		some, err := store.Value[bool](t.Context(), n.db, `select exists (select 1 from users)`)
		return err == nil && some
	})
	p := signIn(t, n.BaseURL, "admin", adminPassword)
	p.api("POST", "/discoveries", `{"name":"目录","kind":"catalog","url":"`+catalog.URL+`","everyMinutes":10,"auto":true,"grouped":true}`, nil)
	var groups []control.Server
	until(t, "自动建好 MCP Server", func() bool {
		p.api("GET", "/servers", "", &groups)
		return len(groups) == 1 && groups[0].Slug == "orders" && groups[0].Tools > 0
	})

	var pending []control.Detail
	p.api("GET", "/review", "", &pending)
	var decisions []control.Decision
	for _, d := range pending {
		decisions = append(decisions, control.Decision{Revision: d.Next.ID, Edits: d.Next.Edits, Approve: true})
	}
	p.api("POST", "/review", jsonText(decisions), nil)
	at := fmt.Sprint("/servers/", groups[0].ID)
	var plan control.Plan
	p.api("GET", at+"/plan", "", &plan)
	p.api("POST", at+"/publish", `{"hash":"`+plan.Hash+`"}`, nil)
	p.api("POST", "/policies", `{"subject":"*","access":"read","effect":"allow"}`, nil)
	token := p.token()
	until(t, "能调用服务发现的工具", func() bool {
		status, body := raw(t, n.Addr, token, "getOrder", `{"id":"A1001"}`)
		return status == 200 && strings.Contains(body, "A1001")
	})
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// wire 转发到数据库，可以随时剪断和接上。
type wire struct {
	net.Listener
	mu    sync.Mutex
	cut   bool
	conns map[net.Conn]bool
}

// through 返回经过这根线的数据库地址。
func through(t *testing.T, dsn string) (*wire, string) {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	w := &wire{Listener: l, conns: map[net.Conn]bool{}}
	t.Cleanup(func() { l.Close(); w.set(true) })
	real := net.JoinHostPort(cfg.Host, jsonText(cfg.Port))
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			w.mu.Lock()
			db, err := net.Dial("tcp", real)
			if w.cut || err != nil {
				c.Close()
			} else {
				w.conns[c], w.conns[db] = true, true
				go func() { io.Copy(c, db); c.Close() }()
				go func() { io.Copy(db, c); db.Close() }()
			}
			w.mu.Unlock()
		}
	}()
	return w, strings.Replace(dsn, real, l.Addr().String(), 1)
}

func (w *wire) set(cut bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cut = cut
	for c := range w.conns {
		c.Close()
	}
	clear(w.conns)
}

// TestDatabaseDown 数据库断开时，正在用的 agent 继续用；要靠数据库才能保证安全的，一律拒绝。
func TestDatabaseDown(t *testing.T) {
	t.Parallel()
	backend := httptest.NewServer(demo.New())
	t.Cleanup(backend.Close)
	line, dsn := through(t, storetest.NewDSN(t))
	file := filepath.Join(t.TempDir(), "snapshot")
	keep := func(c *config) { c.Snapshot = file }
	n := launch(t, dsn, "", "all", keep)
	n.seeded(t, backend.URL)
	until(t, "换上第一个版本，并存下来", func() bool { _, err := os.Stat(file); return err == nil && n.gateway.Version() == "1" })
	boss := signIn(t, n.BaseURL, "admin", adminPassword)
	token, unused := boss.token(), boss.token()
	read := func(addr, token string) (int, string) { return raw(t, addr, token, "getOrder", `{"id":"A1002"}`) }
	if status, body := read(n.Addr, token); status != 200 {
		t.Fatalf("%d %s", status, body)
	}

	line.set(true)
	if status, body := read(n.Addr, token); status != 200 || !strings.Contains(body, "A1002") {
		t.Errorf("数据库断开后，验过的令牌要能继续读：%d %s", status, body)
	}
	if status, body := read(n.Addr, unused); status != 500 {
		t.Errorf("没验过的令牌这时验不了，要说是网关的问题，不能说令牌不对，不然客户端会让用户重新登录：%d %s", status, body)
	}
	if _, body := raw(t, n.Addr, token, "refundOrder", `{"id":"A1002","body":{"amountCents":1}}`); !strings.Contains(body, `"isError":true`) {
		t.Errorf("记不下用户的确认，写操作就不能执行：%s", body)
	}
	if _, order := get(t, backend.URL+"/orders/A1002"); !strings.Contains(order, `"refundedCents":0`) {
		t.Errorf("不该退款：%s", order)
	}
	until(t, "把写不进库的调用日志改写到日志里", func() bool { return n.audit.logged.Load() >= 2 })
	if status, _ := get(t, "http://"+n.OpsAddr+"/readyz"); status != 200 {
		t.Errorf("还能干活，不该让负载均衡摘掉：%d", status)
	}

	// 这时候重启：没有数据库，靠存档也要能起来。
	n.stop()
	sealed, _ := os.ReadFile(file)
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 || bytes.Contains(sealed, []byte("orders")) {
		t.Errorf("存档只有自己能读，内容要加密：%v", info.Mode())
	}
	again := launch(t, dsn, n.BaseURL, "all", keep)
	until(t, "靠存档启动", func() bool { return again.ready.Load() })
	if again.gateway.Version() != "1" || !again.gateway.Has("orders") {
		t.Errorf("版本 %q", again.gateway.Version())
	}
	if status, body := read(again.Addr, token); status != 500 {
		t.Errorf("%d %s", status, body)
	}
	other := launch(t, dsn, n.BaseURL, "all", func(c *config) { keep(c); c.Secrets = [][]byte{bytes.Repeat([]byte{8}, 32)} })
	time.Sleep(200 * time.Millisecond)
	if other.ready.Load() {
		t.Error("主密钥不对，不能用别人的存档")
	}
	other.stop()

	line.set(false)
	until(t, "数据库恢复后自己接上", func() bool { status, _ := read(again.Addr, token); return status == 200 })
	again.publish(t, "getOrder", func(s *control.ServerTool) { s.Alias = "read_order" })
	until(t, "恢复后还能收到新版本", func() bool { return again.gateway.Version() == "2" })
}

// TestOldSnapshot 升级时数据库正好连不上，靠旧版网关留下的存档也能启动，连上之后换成新的。
func TestOldSnapshot(t *testing.T) {
	t.Parallel()
	backend := httptest.NewServer(demo.New())
	t.Cleanup(backend.Close)
	line, dsn := through(t, storetest.NewDSN(t))
	file := filepath.Join(t.TempDir(), "snapshot")
	keep := func(c *config) { c.Snapshot = file }
	n := launch(t, dsn, "", "all", keep)
	n.seeded(t, backend.URL)
	until(t, "换上第一个版本，并存下来", func() bool { _, err := os.Stat(file); return err == nil && n.gateway.Version() == "1" })
	n.stop()
	sealed, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var old snapshot
	if err := n.db.Unseal(forSnapshot, sealed, &old); err != nil {
		t.Fatal(err)
	}
	for i := range old.Release.Servers { // 旧版的存档里没有这两项，整体的版本号又恰好和现在一样
		old.Release.Servers[i].ID, old.Release.Servers[i].Version = 0, 0
	}
	if sealed, err = n.db.Seal(forSnapshot, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, sealed, 0o600); err != nil {
		t.Fatal(err)
	}
	line.set(true)
	again := launch(t, dsn, n.BaseURL, "all", keep)
	until(t, "靠旧存档启动", func() bool { return again.ready.Load() })
	if s := again.gateway.Servers(); len(s) != 1 || s[0].Slug != "orders" || len(s[0].Tools) != 3 || s[0].ID != 0 {
		t.Errorf("%+v", s)
	}
	line.set(false)
	until(t, "连上数据库后换成新的", func() bool { s := again.gateway.Servers(); return len(s) == 1 && s[0].ID != 0 && s[0].Version == 1 })
}

// TestShutdown 收到退出信号后，先告诉负载均衡，再处理完手上的请求，调用日志一条不丢。
func TestShutdown(t *testing.T) {
	t.Parallel()
	dsn := storetest.NewDSN(t)
	started := make(chan bool, 1)
	orders := demo.New()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orders/A1001" {
			started <- true
			time.Sleep(700 * time.Millisecond)
		}
		orders.ServeHTTP(w, r)
	}))
	t.Cleanup(backend.Close)
	n := launch(t, dsn, "", "all", func(c *config) { c.Drain = 300 * time.Millisecond })
	n.seeded(t, backend.URL)
	until(t, "换上第一个版本", func() bool { return n.gateway.Version() == "1" })
	token := signIn(t, n.BaseURL, "admin", adminPassword).token()

	answer := make(chan string, 1)
	go func() { _, body := raw(t, n.Addr, token, "getOrder", `{"id":"A1001"}`); answer <- body }()
	select {
	case <-started:
	case body := <-answer:
		t.Fatalf("请求没到后端：%s", body)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- n.stop() }()
	until(t, "说自己要退出了", func() bool { return n.leaving.Load() })
	if status, _ := get(t, "http://"+n.OpsAddr+"/readyz"); status != 503 {
		t.Errorf("readyz 返回 %d", status)
	}
	if status, body := raw(t, n.Addr, token, "getOrder", `{"id":"A1002"}`); status != 200 {
		t.Errorf("负载均衡还没摘掉之前，新请求照样要接：%d %s", status, body)
	}
	if err := <-stopped; err != nil {
		t.Error(err)
	}
	if body := <-answer; !strings.Contains(body, "A1001") {
		t.Errorf("手上的请求没有处理完：%s", body)
	}
	db, err := store.Open(t.Context(), dsn, store.NewSealer(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n, err := store.Value[int](t.Context(), db, `select count(*) from calls where outcome = 'ok'`); n != 2 || err != nil {
		t.Errorf("退出前要写完调用日志，写了 %d 条 %v", n, err)
	}
}

func TestReadConfig(t *testing.T) {
	good := map[string]string{"DATABASE_URL": "postgres://db/x", "BASE_URL": "https://MCP.example.com/", "GATEWAY_SECRETS": newSecret() + "," + newSecret()}
	read := func(change map[string]string) (config, error) {
		return readConfig(func(k string) string {
			if v, ok := change[k]; ok {
				return v
			}
			return good[k]
		})
	}
	c, err := read(map[string]string{"OIDC_ISSUER": "https://sso", "OIDC_CLIENT_ID": "gw", "OIDC_ROLE_MAP": "platform=admin, dev=viewer", "OIDC_SCOPES": "openid groups"})
	if err != nil || c.BaseURL != "https://mcp.example.com" || c.Addr != ":8080" || c.OpsAddr != ":9090" || c.AuditDays != 90 || c.Drain != 5*time.Second || len(c.Secrets) != 2 ||
		c.OIDC.RoleMap["dev"] != "viewer" || len(c.OIDC.Scopes) != 2 {
		t.Errorf("%+v %v", c, err)
	}
	if c, err := read(map[string]string{"OPS_ADDR": "off", "BASE_URL": "http://localhost:8080"}); err != nil || c.OpsAddr != "" || c.OIDC != nil {
		t.Errorf("%+v %v", c, err)
	}
	if c, err := read(map[string]string{"MESH_ADDR": "127.0.0.1:15001", "MESH_HEADERS": "X-Service={host}, X-Caller=mcp-gateway", "MESH_BYPASS": ".corp.example.com"}); err != nil ||
		c.Mesh.Headers["X-Service"] != "{host}" || c.Mesh.Headers["X-Caller"] != "mcp-gateway" || c.Mesh.Bypass != ".corp.example.com" {
		t.Errorf("%+v %v", c.Mesh, err)
	}
	sso := map[string]string{"OIDC_ISSUER": "https://sso", "OIDC_CLIENT_ID": "gw"}
	for _, x := range []struct {
		sso    bool
		signUp string
		want   bool
	}{{false, "", true}, {false, "false", false}, {true, "", false}, {true, "true", true}} {
		env := map[string]string{"SIGNUP": x.signUp}
		if x.sso {
			maps.Copy(env, sso)
		}
		if c, err := read(env); err != nil || c.SignUp != x.want {
			t.Errorf("%+v：%v %v", x, c.SignUp, err)
		}
	}
	if _, err := read(map[string]string{"MESH_ADDR": "127.0.0.1:15001", "MESH_HEADERS": "X-Service"}); err == nil || !strings.Contains(err.Error(), "MESH_HEADERS") {
		t.Errorf("请求头缺少值时应该报错：%v", err)
	}
	for name, v := range map[string]string{"MESH_ADDR": "http://127.0.0.1:15001", "MESH_HEADERS": "A=b", "MESH_BYPASS": "10.0.0.0/8", "DATABASE_URL": "", "BASE_URL": "http://mcp.example.com", "GATEWAY_SECRETS": "c2hvcnQ=", "AUDIT_DAYS": "-1", "DRAIN_SECONDS": "5s", "TWO_PERSON": "是", "SIGNUP": "是", "OIDC_ISSUER": "https://sso", "OPS_ADDR": "off"} {
		_, err := read(map[string]string{name: v})
		if name != "OPS_ADDR" && (err == nil || !strings.Contains(err.Error(), name)) {
			t.Errorf("%s=%q 应该报错，并写明是哪一项：%v", name, v, err)
		}
	}
	for _, v := range []string{"", "mcp.example.com", "https://mcp.example.com/gw", "https://a:b@mcp.example.com", "https://mcp.example.com?x=1", "ftp://localhost", "http://localhost.example.com"} {
		if got, err := checkBase(v); err == nil {
			t.Errorf("BASE_URL=%q 应该报错，得到 %q", v, got)
		}
	}
	if _, err := read(map[string]string{"DATABASE_URL": "", "BASE_URL": "", "GATEWAY_SECRETS": ""}); strings.Count(err.Error(), "\n") != 2 {
		t.Errorf("要一次列出全部问题：%v", err)
	}
}

func TestWriteBackends(t *testing.T) {
	var out strings.Builder
	writeBackends(&out, []egress.Backend{{Host: "orders:8080", OK: 2, Out: 1}})
	if !strings.HasSuffix(out.String(), "gauge\nmcp_backend_addresses{host=\"orders:8080\",state=\"ok\"} 2\nmcp_backend_addresses{host=\"orders:8080\",state=\"out\"} 1\n") {
		t.Error(out.String())
	}
}

// TestPreviewCommand 没填全的时候，要说清楚该加哪个参数。
func TestPreviewCommand(t *testing.T) {
	const paths = `"paths":{"/a":{"get":{"summary":"查询订单","responses":{}}}}}`
	docs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"openapi":"3.0.3","servers":[{"url":"http://orders.internal"}],`+paths)
	}))
	defer docs.Close()
	local := filepath.Join(t.TempDir(), "openapi.json")
	if err := os.WriteFile(local, []byte(`{"openapi":"3.0.3",`+paths), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want string // 空的表示应当成功
	}{
		{nil, "请填写接口定义的地址"},
		{[]string{"-file", "/no/such"}, "无法读取文件 /no/such"},
		{[]string{"-file", local}, "请使用 -option baseURL=地址 指定"},
		{[]string{docs.URL}, "请使用 -option baseURL=http://orders.internal 指定"},
		{[]string{"-url", docs.URL, "-option", "baseURL=http://orders.internal"}, ""},
		{[]string{"-file", local, "-option", "baseURL=http://orders.internal"}, ""},
	} {
		err := previewCommand(t.Context(), c.args)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%q 应当提示 %q，实际是 %v", c.args, c.want, err)
		}
	}
}

// TestCommands 运维命令：建账号、重置密码、换主密钥。
func TestCommands(t *testing.T) {
	old, now := newSecret(), newSecret()
	t.Setenv("DATABASE_URL", storetest.NewDSN(t))
	t.Setenv("GATEWAY_SECRETS", old)
	t.Setenv("USER_PASSWORD", "first password")
	run := func(f func(context.Context, []string) error, args ...string) {
		t.Helper()
		if err := f(t.Context(), args); err != nil {
			t.Fatal(err)
		}
	}
	login := func(password string) (*identity.User, error) {
		db, err := openStore(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		return identity.New(db, identity.Config{}).Login(t.Context(), "Root", password, "")
	}
	run(userCommand, "-name", "root", "-roles", "admin,dev")
	if u, err := login("first password"); err != nil || !slices.Equal(u.Roles, []string{"admin", "dev"}) {
		t.Fatalf("%+v %v", u, err)
	}
	t.Setenv("USER_PASSWORD", "second password")
	run(userCommand, "-name", "root")
	if u, err := login("second password"); err != nil || len(u.Roles) != 2 {
		t.Errorf("重设口令不该动角色：%+v %v", u, err)
	}
	if _, err := login("first password"); err == nil {
		t.Error("旧口令不能再用")
	}

	// 换主密钥：先一起用，重新加密，再去掉旧的。
	seal := func() []byte {
		db, err := openStore(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var sealed []byte
		if err := db.QueryRow(t.Context(), `select secret from credentials where name = 'k'`).Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	db, err := openStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `insert into credentials (name, kind, hosts, updated_by) values ('k', 'header', '{x.example.com}', 't')`); err != nil {
		t.Fatal(err)
	}
	id, _ := store.Value[int64](t.Context(), db, `select id from credentials where name = 'k'`)
	secret, _ := db.Seal(store.ForCredential(id), "s3cret")
	db.Exec(t.Context(), `update credentials set secret = $1`, secret)
	db.Close()
	before := seal()
	t.Setenv("GATEWAY_SECRETS", now+","+old)
	run(rekeyCommand)
	t.Setenv("GATEWAY_SECRETS", now)
	after := seal()
	db, _ = openStore(t.Context())
	defer db.Close()
	var plain string
	if err := db.Unseal(store.ForCredential(id), after, &plain); err != nil || plain != "s3cret" || bytes.Equal(before, after) {
		t.Errorf("换完之后，只用新密钥就要能解开：%q %v", plain, err)
	}
	if raw, err := base64.StdEncoding.DecodeString(newSecret()); err != nil || len(raw) != 32 {
		t.Errorf("%d %v", len(raw), err)
	}
}

func TestMetricsText(t *testing.T) {
	m := newMetrics()
	for _, ms := range []int{5, 30, 40000} {
		m.call(gateway.Event{Server: `a"b`, Tool: "t", Outcome: "ok", Duration: time.Duration(ms) * time.Millisecond})
	}
	var b strings.Builder
	m.write(&b)
	for _, want := range []string{
		`mcp_calls_total{server="a\"b",tool="t",outcome="ok"} 3`, `mcp_call_seconds_bucket{server="a\"b",le="0.01"} 1`, `mcp_call_seconds_bucket{server="a\"b",le="0.05"} 2`,
		`mcp_call_seconds_bucket{server="a\"b",le="30"} 2`, `mcp_call_seconds_bucket{server="a\"b",le="+Inf"} 3`, `mcp_call_seconds_count{server="a\"b"} 3`,
	} {
		if !strings.Contains(b.String(), want+"\n") {
			t.Errorf("缺少 %s：\n%s", want, b.String())
		}
	}
	if got := clean("a\x00b\xffc"); got != "ab?c" {
		t.Errorf("数据库存不了的字符要去掉：%q", got)
	}
}
