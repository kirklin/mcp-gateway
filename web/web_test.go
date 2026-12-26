package web

import (
	"bytes"
	"compress/gzip"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mcp-gateway/confirm"
	"mcp-gateway/control"
	"mcp-gateway/credential"
	"mcp-gateway/discovery"
	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/internal/demo"
	"mcp-gateway/protocol/httpapi"
	"mcp-gateway/store"
	"mcp-gateway/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

const password = "correct horse 1"

type env struct {
	t       *testing.T
	url     string
	cfg     Config
	demo    string
	catalog string
	db      *store.Store
	handler atomic.Pointer[http.Handler]
}

// setup 起一个真实的管理端，后面接示例订单服务。
func setup(t *testing.T) *env {
	t.Helper()
	t.Parallel()
	db := storetest.New(t)
	backend := httptest.NewServer(demo.New())
	t.Cleanup(backend.Close)
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { // 一份服务目录，里面有示例服务和一个连不上的
		fmt.Fprintf(w, `{"services": [{"name": "示例", "protocol": "http", "url": "%s/openapi.yaml", "options": {"baseURL": "%[1]s"}, "owners": ["role:team-orders"]}, {"name": "gone", "protocol": "http", "url": "http://127.0.0.1:1/x"}, {"name": "bad"}]}`, backend.URL)
	}))
	t.Cleanup(catalog.Close)
	e := &env{t: t, demo: backend.URL, catalog: catalog.URL, db: db}
	srv := httptest.NewUnstartedServer(nil)
	base := "http://" + srv.Listener.Addr().String()
	var gw *gateway.Gateway
	creds := credential.New(db, base, http.DefaultClient, http.DefaultClient)
	ids := identity.New(db, identity.Config{BaseURL: base, HTTP: http.DefaultClient, Internal: http.DefaultClient, Keys: creds, Known: func(s string) bool { return s == "orders" }})
	pages := confirm.New(db, base)
	protocols := map[string]gateway.Protocol{"http": httpapi.New(http.DefaultClient)}
	gw, err := gateway.New(gateway.Config{BaseURL: base, Secret: make([]byte, 32), Protocols: protocols, Verify: ids.Verify, Allow: ids.Allow, Credentials: creds.Credentials, Approve: pages.Approve})
	if err != nil {
		t.Fatal(err)
	}
	e.cfg = Config{BaseURL: base, DB: db, Identity: ids, Credentials: creds, Confirm: pages, Gateway: gw, Protocols: []ProtocolInfo{{ID: "http", Title: "HTTP", Options: []OptionInfo{}}}, Finders: []FinderInfo{{ID: "catalog", Title: "服务目录"}},
		Control: control.New(db, creds, control.Config{Protocols: protocols, Finders: map[string]discovery.Finder{"catalog": discovery.Catalog(http.DefaultClient, false)}, Check: gw.Check})}
	h, err := New(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.handler.Store(&h)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*e.handler.Load()).ServeHTTP(w, r) })
	srv.Start()
	t.Cleanup(srv.Close)
	e.url = srv.URL
	// 直接写进数据库，密码摘要只算一轮，免得每次登录都要等。
	key, _ := pbkdf2.Key(sha256.New, password, []byte("salt"), 1, 32)
	b64 := base64.RawStdEncoding
	hash := "pbkdf2-sha256$1$" + b64.EncodeToString([]byte("salt")) + "$" + b64.EncodeToString(key)
	for name, roles := range map[string][]string{"root": {identity.Admin}, "ed": {identity.Editor}, "vic": {identity.Viewer}, "olga": {"team-orders"}, "nobody": {}} {
		if _, err := db.Exec(t.Context(), `insert into users (name, password, roles) values ($1, $2, $3)`, name, hash, roles); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// browser 是一个登录了的浏览器。name 为空就是没登录。
type browser struct {
	*http.Client
	t   *testing.T
	url string
}

func (e *env) browser(name string) *browser {
	e.t.Helper()
	jar, _ := cookiejar.New(nil)
	b := &browser{&http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, e.t, e.url}
	if name != "" {
		if res, body := b.form("/login", url.Values{"name": {name}, "password": {password}}); res.StatusCode != 303 {
			e.t.Fatalf("%s 登录不了：%d %s", name, res.StatusCode, body)
		}
	}
	return b
}

func (b *browser) send(req *http.Request) (*http.Response, string) {
	b.t.Helper()
	res, err := b.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

func (b *browser) get(path string) (*http.Response, string) {
	b.t.Helper()
	req, _ := http.NewRequest("GET", b.url+path, nil)
	return b.send(req)
}

func (b *browser) form(path string, v url.Values) (*http.Response, string) {
	b.t.Helper()
	req, _ := http.NewRequest("POST", b.url+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return b.send(req)
}

// api 调一个管理接口，返回状态码和解析好的回答。
func (b *browser) api(method, path string, body any) (int, any) {
	b.t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, b.url+"/api"+path, bytes.NewReader(raw))
	if method != "GET" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	res, text := b.send(req)
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		b.t.Fatalf("%s %s 返回的不是 JSON：%s", method, path, text)
	}
	return res.StatusCode, v
}

func (b *browser) must(method, path string, body any) map[string]any {
	b.t.Helper()
	status, v := b.api(method, path, body)
	if status != 200 {
		b.t.Fatalf("%s %s：%d %v", method, path, status, v)
	}
	m, _ := v.(map[string]any)
	return m
}

type obj = map[string]any

// fill 走一遍完整流程，让每个接口都有内容可返回。
func (e *env) fill(b *browser) {
	e.t.Helper()
	cred := b.must("POST", "/credentials", obj{"name": "key", "kind": "header", "hosts": []string{"unused.example.com"}, "settings": obj{"name": "X-Key"}, "secret": "s3cret-value"})
	b.must("POST", "/credentials", obj{"name": "third", "kind": "user", "hosts": []string{"api.example.com"}, "settings": obj{"authorizeUrl": "https://idp.example.com/a", "tokenUrl": "https://idp.example.com/t", "clientId": "c"}})
	src := b.must("POST", "/sources", obj{"name": "orders", "protocol": "http", "url": e.demo + "/openapi.yaml", "options": obj{"baseURL": e.demo}, "owners": []string{"role:team-orders"}, "everyMinutes": 60})
	_, pending := b.api("GET", "/review", nil)
	var decisions []obj
	var tools []obj
	for _, d := range pending.([]any) {
		next := d.(obj)["next"].(obj)
		decisions = append(decisions, obj{"revision": next["id"], "edits": next["edits"], "approve": true})
		tools = append(tools, obj{"toolId": d.(obj)["id"], "projection": true})
	}
	if out := b.must("POST", "/review", decisions); len(out["failed"].([]any)) != 0 {
		e.t.Fatal(out)
	}
	server := b.must("POST", "/servers", obj{"slug": "orders", "title": "订单"})
	b.must("PUT", fmt.Sprintf("/servers/%v/tools", server["id"]), tools)
	b.must("POST", "/policies", obj{"subject": "*", "access": "all", "effect": "allow"})
	at := fmt.Sprintf("/servers/%v", server["id"])
	b.must("POST", at+"/publish", obj{"hash": b.must("GET", at+"/plan", nil)["hash"], "note": "第一版"})
	b.must("PUT", at, obj{"slug": "orders", "title": "订单", "instructions": "先查再改"}) // 留一处没发布的变更
	b.must("POST", "/discoveries", obj{"name": "目录", "kind": "catalog", "url": e.catalog, "everyMinutes": 10, "trustOwners": true})
	b.must("POST", "/discoveries", obj{"name": "上报", "kind": "register", "everyMinutes": 10})
	b.must("POST", "/tokens", obj{"name": "脚本", "days": 30})
	b.must("POST", "/agents", obj{"id": "helper", "title": "客服助手", "owners": []string{"role:team-orders"}, "redirectUris": []string{"https://helper.example.com/cb"}})
	if _, err := e.db.Exec(e.t.Context(), `insert into calls (at, user_name, agent, via, server, tool, write, outcome, ms) values (now(), 'root', 'a', '{}', 'orders', 'get_order', false, 'ok', 5), (now(), 'vic', '@helper', '{@planner}', 'orders', 'get_order', false, 'failed', 9)`); err != nil {
		e.t.Fatal(err)
	}
	release, err := e.cfg.Control.Live(e.t.Context(), gateway.Release{})
	if err != nil {
		e.t.Fatal(err)
	}
	rules, _ := e.cfg.Identity.Policies(e.t.Context())
	e.cfg.Identity.SetPolicies(rules)
	if err := e.cfg.Gateway.Load(release); err != nil {
		e.t.Fatal(err)
	}
	_, _ = cred, src
}

var reads = []string{"/me", "/mine", "/overview", "/stats", "/stats?span=month&zone=Asia/Shanghai", "/calls/trend?span=week", "/sources", "/tools", "/tools/1", "/review", "/servers", "/servers/1", "/servers/1/plan", "/servers/1/versions", "/servers/1/versions/1/changes", "/unpublished", "/rollouts", "/policies", "/credentials", "/users", "/agents", "/calls", "/changes", "/discoveries", "/found"}

// TestNoNullLists 界面直接遍历这些列表，所以空的也必须是 []，不能是 null。
func TestNoNullLists(t *testing.T) {
	e := setup(t)
	root := e.browser("root")
	// 这些字段空着就是没有，不是列表。
	fine := regexp.MustCompile(`\.(lastLoginAt|usedAt|connectedAt|reviewedBy|reviewedAt|removedAt|checkedAt|changedAt|nextCheckAt|credentialId|importUser|clientId|resource|oldUntil|issuer|subject|servers|liveBy|liveAt|version|useCredential|sourceId|missingSince|follows|serverId|number|current|next|pending|mask|detail|detail\.credential|rule)$|^[^.]*\.data$`)
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case nil:
			if !fine.MatchString(path) {
				t.Errorf("%s 是 null", path)
			}
		case map[string]any:
			for k, x := range v {
				walk(path+"."+k, x)
			}
		case []any:
			for _, x := range v {
				walk(path+"[]", x)
			}
		}
	}
	check := func(when string) {
		for _, p := range reads {
			status, v := root.api("GET", p, nil)
			if status != 200 && !(when == "空的" && status == 404) {
				t.Errorf("%s时 GET %s：%d %v", when, p, status, v)
			}
			walk(when+p, v)
		}
	}
	check("空的")
	e.fill(root)
	check("有内容")
	status, v := root.api("POST", "/policies/test", obj{"user": "vic"})
	walk("policies/test", v)
	if status != 200 || len(v.(obj)["tools"].([]any)) != 3 {
		t.Errorf("%v", v)
	}
	_, v = root.api("POST", "/sources/preview", obj{"protocol": "http", "url": e.demo + "/openapi.yaml", "options": obj{"baseURL": e.demo}})
	walk("preview", v)
	raw, _ := json.Marshal(v)
	if status, all := root.api("GET", "/credentials", nil); status != 200 || strings.Contains(fmt.Sprint(all), "s3cret") || strings.Contains(string(raw), "s3cret") {
		t.Error("密钥不能返回给界面")
	}
}

// TestPermissions 逐个接口核对：没登录、只看、编辑、负责人、管理员各能做什么。
func TestPermissions(t *testing.T) {
	e := setup(t)
	e.fill(e.browser("root"))
	people := map[string]*browser{"": e.browser(""), "nobody": e.browser("nobody"), "olga": e.browser("olga"), "vic": e.browser("vic"), "ed": e.browser("ed")}
	const all, view, edit, admin = "nobody olga vic ed", "olga vic ed", "ed", ""
	for _, c := range []struct {
		method, path string
		body         any
		who          string // 除了管理员，还有谁能过权限这一关
	}{
		{"GET", "/me", nil, all}, {"GET", "/mine", nil, all}, {"GET", "/calls", nil, all}, {"GET", "/calls/trend", nil, all}, {"GET", "/stats", nil, view},
		{"GET", "/overview", nil, view}, {"GET", "/sources", nil, view}, {"GET", "/tools", nil, view}, {"GET", "/tools/1", nil, view}, {"GET", "/review", nil, view},
		{"GET", "/servers", nil, view}, {"GET", "/servers/1", nil, view}, {"GET", "/servers/1/plan", nil, view}, {"GET", "/servers/1/versions", nil, view}, {"GET", "/servers/1/versions/1/changes", nil, view}, {"GET", "/unpublished", nil, view}, {"GET", "/rollouts", nil, view},
		{"GET", "/policies", nil, view}, {"POST", "/policies/test", obj{"user": "vic"}, view}, {"GET", "/credentials", nil, view}, {"GET", "/changes", nil, view},
		{"GET", "/agents", nil, view}, {"POST", "/agents", obj{"id": "??"}, admin}, {"PUT", "/agents/helper", obj{"audiences": []string{"??"}}, admin}, {"DELETE", "/agents/none", nil, admin}, {"POST", "/agents/helper/secret", obj{}, "olga"},
		{"GET", "/discoveries", nil, view}, {"GET", "/found", nil, view}, {"POST", "/found", obj{"ids": []int{1}, "action": "??"}, all}, // 每个服务谁能添加，由 control 的测试核对
		{"POST", "/discoveries", obj{}, admin}, {"PUT", "/discoveries/1", obj{}, admin}, {"DELETE", "/discoveries/99", nil, admin}, {"POST", "/discoveries/1/check", obj{}, admin}, {"POST", "/discoveries/2/token", obj{}, admin},
		{"GET", "/users", nil, admin}, {"POST", "/users", obj{"name": "x"}, admin}, {"PUT", "/users/1", obj{}, admin}, {"POST", "/users/1/password", obj{}, admin},
		{"POST", "/policies", obj{}, admin}, {"DELETE", "/policies/1", nil, admin}, {"POST", "/credentials", obj{}, admin}, {"PUT", "/credentials/1", obj{}, admin}, {"DELETE", "/credentials/1", nil, admin}, {"POST", "/keys", obj{}, admin},
		{"POST", "/sources/preview", obj{}, edit}, {"POST", "/sources", obj{"name": "n", "url": "u"}, edit}, {"DELETE", "/sources/1", nil, edit}, {"POST", "/servers", obj{"slug": "??"}, edit}, {"PUT", "/servers/1/tools", []obj{{"toolId": 99}}, edit}, {"DELETE", "/servers/1", nil, edit},
		{"PUT", "/tools/1", obj{"description": ""}, "olga ed"}, {"POST", "/sources/1/check", obj{}, "olga ed"},
		{"POST", "/servers/1/publish", obj{"hash": "x"}, admin}, {"POST", "/servers/1/versions/9/activate", obj{}, admin}, {"POST", "/servers/1/offline", obj{}, admin},
	} {
		for name, b := range people {
			status, v := b.api(c.method, c.path, c.body)
			want := slices.Contains(strings.Fields(c.who), name)
			switch {
			case name == "" && status != 401:
				t.Errorf("没登录时 %s %s 返回 %d，应该是 401", c.method, c.path, status)
			case name != "" && want == (status == 403) || status >= 500 || status == 401 && name != "":
				t.Errorf("%s 做 %s %s 返回 %d %v", name, c.method, c.path, status, v)
			}
		}
	}
	// 普通人只看得到自己的调用日志，就算他指名要看别人的。
	_, v := people["nobody"].api("GET", "/calls?user=root", nil)
	if len(v.([]any)) != 0 {
		t.Errorf("看到了别人的记录：%v", v)
	}
	if _, v := people["nobody"].api("GET", "/calls/trend?user=root", nil); v.(obj)["total"].(obj)["ok"] != 0.0 {
		t.Errorf("从趋势里看到了别人的次数：%v", v)
	}
	if _, v := people["vic"].api("GET", "/calls/trend?user=root", nil); v.(obj)["total"].(obj)["ok"] != 1.0 {
		t.Errorf("%v", v)
	}
	if _, v := people["vic"].api("GET", "/calls?user=root&outcome=ok,failed", nil); len(v.([]any)) != 1 {
		t.Errorf("%v", v)
	}
	for agent, n := range map[string]int{"@helper": 1, "@planner": 1, "a": 1, "@other": 0} { // 调用链上的都要能查到
		if _, v := people["vic"].api("GET", "/calls?agent="+agent, nil); len(v.([]any)) != n {
			t.Errorf("按 %s 查找：%v", agent, v)
		}
	}
}

// TestRegister 服务用注册令牌注册自己，用别的身份都不行。
func TestRegister(t *testing.T) {
	e := setup(t)
	root := e.browser("root")
	token := root.must("POST", "/discoveries", obj{"name": "上报", "kind": "register", "everyMinutes": 3})["token"].(string)
	report := func(auth, body string) (int, string) {
		req, _ := http.NewRequest("POST", e.url+"/api/register", strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		res, text := e.browser("").send(req)
		return res.StatusCode, strings.TrimSpace(text)
	}
	good := `{"name": "orders", "protocol": "http", "url": "` + e.demo + `/openapi.yaml", "options": {"baseURL": "` + e.demo + `"}}`
	if status, body := report("Bearer "+token, good); status != 200 || body != `{"state":"new","every":60}` {
		t.Errorf("%d %s", status, body)
	}
	for _, c := range []struct {
		auth, body string
		status     int
		want       string
	}{
		{"", good, 401, "请在请求头 Authorization 中提供注册令牌"}, {"Bearer x", good, 401, "注册令牌无效"}, {"Bearer " + token, "{", 400, "请求体无效"},
		{"Bearer " + token, `{"name": "a"}`, 400, "缺少协议类型"}, {"Bearer " + token, `{"name": "` + strings.Repeat("x", 70<<10) + `"}`, 400, "请求体无效"},
	} {
		if status, body := report(c.auth, c.body); status != c.status || !strings.Contains(body, c.want) {
			t.Errorf("%d %s，应为 %d %s", status, body, c.status, c.want)
		}
	}
	_, v := root.api("GET", "/found", nil)
	list := v.([]any)
	if len(list) != 1 {
		t.Fatalf("%v", v)
	}
	if out := root.must("POST", "/found", obj{"ids": []any{list[0].(obj)["id"]}, "action": "add"}); len(out["failed"].([]any)) != 0 {
		t.Errorf("%v", out)
	}
	if status, body := report("Bearer "+token, good); status != 200 || !strings.Contains(body, `"state":"added"`) {
		t.Errorf("%d %s", status, body)
	}
	if out := root.must("GET", "/overview", nil)["counts"].(obj); out["sources"] != 1.0 || out["found"] != 0.0 {
		t.Errorf("%v", out)
	}
}

func TestSessions(t *testing.T) {
	e := setup(t)
	b := e.browser("")
	for want, v := range map[string]url.Values{"请填写用户名。": {"password": {"x"}}, "请填写密码。": {"name": {"root"}}} {
		if res, body := b.form("/login", v); res.StatusCode != 400 || !strings.Contains(body, want) {
			t.Errorf("没填全：%d %s，应包含 %s", res.StatusCode, body, want)
		}
	}
	if res, body := b.form("/login", url.Values{"name": {"root"}, "password": {"wrong"}, "next": {"/console/tools?q=a"}}); res.StatusCode != 401 || !strings.Contains(body, "用户名或密码错误") || !strings.Contains(body, `value="/console/tools?q=a"`) {
		t.Errorf("%d %s", res.StatusCode, body)
	}
	for next, want := range map[string]string{"/console/sources/3?tab=x": "/console/sources/3?tab=x", "/confirm/abc": "/confirm/abc", "": "/", "https://evil.example.com": "/", "//evil.example.com": "/", `/\evil.example.com`: "/", "javascript:alert(1)": "/", "/a\r\nSet-Cookie: x=1": "/"} {
		res, _ := b.form("/login", url.Values{"name": {"root"}, "password": {password}, "next": {next}})
		if got := res.Header.Get("Location"); res.StatusCode != 303 || got != want {
			t.Errorf("登录后要去 %q：得到 %q，应为 %q", next, got, want)
		}
	}
	res, _ := b.form("/login", url.Values{"name": {"root"}, "password": {password}})
	c := res.Cookies()[0]
	if c.Name != "mcp_session" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure || c.Path != "/" {
		t.Errorf("%+v", c)
	}
	https := &console{Config: e.cfg, secure: true}
	w := httptest.NewRecorder()
	https.setCookie(w, "session", "x", time.Hour)
	if c := w.Result().Cookies()[0]; c.Name != "__Host-mcp_session" || !c.Secure {
		t.Errorf("用 https 时：%+v", c)
	}

	// 别的网站替用户提交请求，一律拒绝。
	req, _ := http.NewRequest("POST", e.url+"/api/keys", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if res, _ := b.send(req); res.StatusCode != 403 {
		t.Errorf("跨站请求返回 %d", res.StatusCode)
	}
	req, _ = http.NewRequest("POST", e.url+"/api/keys", strings.NewReader("a=1"))
	req.Header.Set("Content-Type", "text/plain")
	for body, want := range map[string]string{"": "请填写地址", `{"name":"` + strings.Repeat("x", maxBody) + `"}`: "内容不能超过20MB"} {
		req, _ := http.NewRequest("PUT", e.url+"/api/sources/999", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if res, text := b.send(req); res.StatusCode == 200 || !strings.Contains(text, want) {
			t.Errorf("%d 字节的内容：%d %s，应包含 %s", len(body), res.StatusCode, text, want)
		}
	}
	if res, _ := b.send(req); res.StatusCode != 415 {
		t.Errorf("不是 JSON 的请求返回 %d", res.StatusCode)
	}

	if res, _ := b.form("/logout", nil); res.StatusCode != 303 {
		t.Errorf("退出返回 %d", res.StatusCode)
	}
	req, _ = http.NewRequest("GET", e.url+"/api/me", nil)
	req.AddCookie(c)
	if res, _ := e.browser("").send(req); res.StatusCode != 401 {
		t.Error("退出之后，原来的会话不能再用")
	}
}

var (
	hiddenField = regexp.MustCompile(`name="(request|credential)" value="([^"]+)"`)
	linkTarget  = regexp.MustCompile(`<a href="([^"]+)">点击继续`)
)

// TestAuthorizePage MCP 客户端登录时，用户看到的那一页。
func TestAuthorizePage(t *testing.T) {
	e := setup(t)
	reg, err := http.Post(e.url+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"<b>坏人</b>","redirect_uris":["http://127.0.0.1:9999/cb","cursor://auth/cb"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var client struct {
		ID string `json:"client_id"`
	}
	json.NewDecoder(reg.Body).Decode(&client)
	ask := func(redirect string) string {
		return "/oauth/authorize?" + url.Values{"response_type": {"code"}, "client_id": {client.ID}, "redirect_uri": {redirect}, "state": {"s1"}, "code_challenge": {strings.Repeat("a", 43)}, "code_challenge_method": {"S256"}, "resource": {e.url + "/orders/mcp"}}.Encode()
	}
	link := ask("http://127.0.0.1:9999/cb")
	res, _ := e.browser("").get(link)
	if want := "/login?next=" + url.QueryEscape(link); res.StatusCode != 303 || res.Header.Get("Location") != want {
		t.Errorf("没登录要先登录，然后回到这一页：%d %s", res.StatusCode, res.Header.Get("Location"))
	}
	b := e.browser("root")
	res, body := b.get(link)
	if res.StatusCode != 200 || strings.Contains(body, "<b>坏人") || !strings.Contains(body, "坏人") || !strings.Contains(body, "本机应用") {
		t.Fatalf("要写清楚客户端是谁、令牌交给谁，名字里的标签不能生效：%d %s", res.StatusCode, body)
	}
	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("同意页不能被别的网站嵌进去：%s", csp)
	}
	if _, all := b.get(strings.Replace(link, url.QueryEscape("/orders/mcp"), url.QueryEscape("/all/mcp"), 1)); !strings.Contains(all, "全部工具") || strings.Contains(body, "全部工具") {
		t.Error("要能看出是一个 server 还是全部工具")
	}
	sealed := hiddenField.FindStringSubmatch(body)[2]
	res, _ = b.form("/oauth/authorize", url.Values{"request": {sealed}, "answer": {"yes"}})
	to, _ := url.Parse(strings.TrimPrefix(res.Header.Get("Refresh"), "0;url="))
	if to == nil || to.Host != "127.0.0.1:9999" || to.Query().Get("code") == "" || to.Query().Get("state") != "s1" || to.Query().Get("iss") != e.url {
		t.Errorf("同意后要带着授权码跳回客户端：%s", res.Header.Get("Refresh"))
	}
	res, _ = b.form("/oauth/authorize", url.Values{"request": {sealed}, "answer": {"no"}})
	if to := res.Header.Get("Refresh"); !strings.Contains(to, "error=access_denied") || strings.Contains(to, "code=") {
		t.Errorf("拒绝：%s", to)
	}
	other := e.browser("vic")
	if res, _ := other.form("/oauth/authorize", url.Values{"request": {sealed}, "answer": {"yes"}}); res.StatusCode != 400 || res.Header.Get("Refresh") != "" {
		t.Errorf("把自己的请求拿给别人点，要拒绝：%d", res.StatusCode)
	}
	if res, _ := b.form("/oauth/authorize", url.Values{"request": {base64.RawURLEncoding.EncodeToString([]byte("forged"))}, "answer": {"yes"}}); res.StatusCode != 400 {
		t.Errorf("伪造的请求：%d", res.StatusCode)
	}
	_, body = b.get(ask("cursor://auth/cb"))
	res, body = b.form("/oauth/authorize", url.Values{"request": {hiddenField.FindStringSubmatch(body)[2]}, "answer": {"yes"}})
	if m := linkTarget.FindStringSubmatch(body); m == nil || !strings.HasPrefix(m[1], "cursor://auth/cb?") {
		t.Errorf("应用自己的链接要能点：%s", body)
	}
	if res, body := b.get(ask("https://evil.example.com/cb")); res.StatusCode != 400 || res.Header.Get("Refresh") != "" {
		t.Errorf("没注册过的跳转地址不能跳过去：%d %s", res.StatusCode, body)
	}
}

// TestAgentLogin 用户登录一个注册过的智能体：页面写明它是注册过的；它要证明身份，才能拿到令牌。
func TestAgentLogin(t *testing.T) {
	e := setup(t)
	root := e.browser("root")
	secret := root.must("POST", "/agents", obj{"id": "helper", "title": "客服助手", "redirectUris": []string{"https://helper.example.com/cb"}})["secret"].(string)
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	_, body := root.get("/oauth/authorize?" + url.Values{"response_type": {"code"}, "client_id": {"helper"}, "redirect_uri": {"https://helper.example.com/cb"}, "state": {"s"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}.Encode())
	for _, want := range []string{"客服助手", "@helper", "已由管理员注册", "全部工具"} {
		if !strings.Contains(body, want) {
			t.Errorf("页面上没有 %q：%s", want, body)
		}
	}
	if strings.Contains(body, "由其自行填写") {
		t.Error("注册过的，名称不是它自己填的")
	}
	res, _ := root.form("/oauth/authorize", url.Values{"request": {hiddenField.FindStringSubmatch(body)[2]}, "answer": {"yes"}})
	to, _ := url.Parse(strings.TrimPrefix(res.Header.Get("Refresh"), "0;url="))
	ask := url.Values{"grant_type": {"authorization_code"}, "client_id": {"helper"}, "code": {to.Query().Get("code")}, "redirect_uri": {"https://helper.example.com/cb"}, "code_verifier": {verifier}}
	if res, body := root.form("/oauth/token", ask); res.StatusCode != 401 {
		t.Errorf("光有授权码不行，还要证明自己是谁：%d %s", res.StatusCode, body)
	}
	ask.Set("client_secret", secret)
	if res, body := root.form("/oauth/token", ask); res.StatusCode != 200 || !strings.Contains(body, "access_token") {
		t.Errorf("%d %s", res.StatusCode, body)
	}
	if res, body := root.get("/oauth/userinfo"); res.StatusCode != 401 || !strings.Contains(res.Header.Get("WWW-Authenticate"), "invalid_token") {
		t.Errorf("没有令牌：%d %s", res.StatusCode, body)
	}
	found := false
	for _, k := range root.must("GET", "/mine", nil)["tokens"].([]any) {
		found = found || k.(obj)["name"] == "@helper" && k.(obj)["resource"] == e.url+"/agents/helper"
	}
	if !found {
		t.Error("「我的」里要能看到，才能撤销")
	}
}

// TestConfirmPage 写操作的确认页：只有本人能看、能点，而且只能点一次。
func TestConfirmPage(t *testing.T) {
	e := setup(t)
	root := e.browser("root")
	id, err := store.Value[int64](t.Context(), e.db, `select id from users where name = 'root'`)
	if err != nil {
		t.Fatal(err)
	}
	page, err := e.cfg.Confirm.Approve(t.Context(), gateway.Approval{Caller: gateway.Caller{ID: id, User: "root", Agent: "脚本", Via: []string{"@planner"}}, Server: "orders", Tool: "refund_order", Args: json.RawMessage(`{"id":"A1","amount":500,"note":"<script>alert(1)</script>"}`), Digest: [32]byte{1}})
	if err != nil || !strings.HasPrefix(page, e.url+"/confirm/") {
		t.Fatalf("%q %v", page, err)
	}
	path := strings.TrimPrefix(page, e.url)
	look := func(want ...string) {
		t.Helper()
		res, body := root.get(path)
		if res.StatusCode != 200 || strings.Contains(body, "<script>") {
			t.Errorf("%d %s", res.StatusCode, body)
		}
		for _, w := range append(want, "refund_order", "@planner → 脚本", "A1", "500", "alert(1)") {
			if !strings.Contains(body, w) {
				t.Errorf("确认页上没有 %q：%s", w, body)
			}
		}
	}
	look(">amount<") // 工具不在线上，没有说明可用，也要让人看到参数
	err = e.cfg.Gateway.Load(gateway.Release{Version: "1", Servers: []gateway.Server{{Slug: "orders", Tools: []gateway.Published{{Tool: gateway.Tool{Name: "refund_order", Description: "退款\n无法撤销。", Protocol: "http",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"amount":{"type":"integer","description":"退款金额，单位为分"},"note":{"type":"string"}}}`), Binding: json.RawMessage(`{"base":"` + e.demo + `","method":"GET","path":"/orders"}`)}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	look("<dd>退款<", ">无法撤销。<", ">退款金额<", ">单位为分<")
	vic := e.browser("vic")
	if res, body := vic.get(path); res.StatusCode != 403 || strings.Contains(body, "refund_order") {
		t.Errorf("别人看不到：%d %s", res.StatusCode, body)
	}
	if res, _ := vic.form(path, url.Values{"answer": {"yes"}}); res.StatusCode != 403 {
		t.Errorf("别人点不了：%d", res.StatusCode)
	}
	if res, body := root.form(path, url.Values{"answer": {"yes"}}); res.StatusCode != 200 || !strings.Contains(body, "已允许") {
		t.Errorf("%d %s", res.StatusCode, body)
	}
	if res, body := root.get(path); res.StatusCode != 200 || !strings.Contains(body, "<h1>已允许</h1>") || strings.Contains(body, `value="yes"`) {
		t.Errorf("%d %s", res.StatusCode, body)
	}
	if res, _ := root.form(path, url.Values{"answer": {"no"}}); res.StatusCode == 200 {
		t.Error("同意过就不能再改主意，操作可能已经执行了")
	}
}

func TestSignUp(t *testing.T) {
	e := setup(t)
	guest := e.browser("")
	if _, body := guest.get("/login"); strings.Contains(body, "/login/signup") {
		t.Error("没开放注册，登录页就不能有入口")
	}
	if res, body := guest.get("/login/signup"); res.StatusCode != 404 || !strings.Contains(body, "未开放注册") {
		t.Errorf("%d %s", res.StatusCode, body)
	}

	e.cfg.Identity = identity.New(e.db, identity.Config{BaseURL: e.url, SignUp: true})
	h, err := New(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.handler.Store(&h)
	guest = e.browser("")
	const next = "/oauth/authorize?a=1&b=2"
	_, body := guest.get("/login?next=" + url.QueryEscape(next))
	if !strings.Contains(body, `href="/login/signup?next=%2foauth%2fauthorize%3fa%3d1%26b%3d2"`) || !strings.Contains(body, "继续为客户端授权") {
		t.Errorf("去注册也要记得原来要去哪：%s", body)
	}
	form := url.Values{"name": {"New@Example.com"}, "note": {"张三，<b>支付组</b>"}, "password": {"short"}, "next": {next}}
	res, body := guest.form("/login/signup", form)
	if res.StatusCode != 400 || !strings.Contains(body, "密码至少需要10个字符。") || !strings.Contains(body, `value="New@Example.com"`) || !strings.Contains(body, `value="张三，&lt;b&gt;支付组&lt;/b&gt;"`) || strings.Contains(body, "short") {
		t.Errorf("填错了要保留填过的，密码除外：%d %s", res.StatusCode, body)
	}
	for want, key := range map[string]string{"请填写用户名。": "name", "请填写密码。": "password", "请填写姓名和部门。": "note"} {
		v := maps.Clone(form)
		v.Set("password", password)
		v.Del(key)
		if res, body := guest.form("/login/signup", v); res.StatusCode != 400 || !strings.Contains(body, want) {
			t.Errorf("没填全：%d %s，应包含 %s", res.StatusCode, body, want)
		}
	}
	form.Set("password", password+password)
	if res, body := guest.form("/login/signup", form); res.StatusCode != 200 || !strings.Contains(body, "已提交") || !strings.Contains(body, "new@example.com") || len(res.Cookies()) != 0 {
		t.Errorf("注册后不会直接登录：%d %s", res.StatusCode, body)
	}
	login := url.Values{"name": {"new@example.com"}, "password": {password + password}, "next": {next}}
	if res, body := guest.form("/login", login); res.StatusCode != 403 || !strings.Contains(body, "等待管理员审核") {
		t.Errorf("%d %s", res.StatusCode, body)
	}

	root := e.browser("root")
	if n := root.must("GET", "/overview", nil)["counts"].(obj)["signUps"]; n != 1.0 {
		t.Errorf("%v", n)
	}
	_, list := root.api("GET", "/users", nil)
	first := list.([]any)[0].(obj)
	if first["pending"] != true || first["note"] != "张三，<b>支付组</b>" {
		t.Errorf("%v", first)
	}
	path := fmt.Sprintf("/users/%v/approve", first["id"])
	if status, _ := e.browser("ed").api("POST", path, obj{}); status != 403 {
		t.Errorf("只有管理员能审核：%d", status)
	}
	root.must("POST", path, obj{"roles": []any{"viewer"}})
	if status, _ := root.api("POST", fmt.Sprintf("/users/%v/reject", first["id"]), obj{}); status != 409 {
		t.Errorf("审核过就不能再驳回：%d", status)
	}
	if res, _ := guest.form("/login", login); res.StatusCode != 303 || res.Header.Get("Location") != next {
		t.Errorf("%d %v", res.StatusCode, res.Header)
	}
}

func TestConsole(t *testing.T) {
	e := setup(t)
	guest, root := e.browser(""), e.browser("root")
	if res, _ := guest.get("/"); res.StatusCode != 302 || res.Header.Get("Location") != "/console/" {
		t.Errorf("首页就是管理界面：%d %s", res.StatusCode, res.Header.Get("Location"))
	}
	if res, _ := guest.get("/console/tools?q=a"); res.StatusCode != 303 || res.Header.Get("Location") != "/login?next=%2Fconsole%2Ftools%3Fq%3Da" {
		t.Errorf("没登录先去登录，之后回到原来的页面：%d %s", res.StatusCode, res.Header.Get("Location"))
	}
	res, shell := root.get("/console/")
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", res.StatusCode, res.Header)
	}
	for _, path := range []string{"/console", "/console/tools/3?tab=x", "/console/nothing"} {
		if res, body := root.get(path); res.StatusCode != 200 || body != shell {
			t.Errorf("每个页面都是同一个外壳：%s %d", path, res.StatusCode)
		}
	}

	// 外壳里的几段脚本要放行，但只放行这几段；别的网页一段都不放行。
	policy := res.Header.Get("Content-Security-Policy")
	inline := 0
	for _, m := range regexp.MustCompile(`(?s)<script([^>]*)>(.*?)</script>`).FindAllStringSubmatch(shell, -1) {
		if strings.Contains(m[1], "src=") {
			continue
		}
		inline++
		sum := sha256.Sum256([]byte(m[2]))
		if !strings.Contains(policy, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") {
			t.Errorf("没有放行：%.80s", m[2])
		}
	}
	if inline == 0 || strings.Count(policy, "sha256-") != inline || strings.Contains(policy, "unsafe") {
		t.Errorf("%d %s", inline, policy)
	}
	res, login := guest.get("/login")
	if strings.Contains(res.Header.Get("Content-Security-Policy"), "sha256-") {
		t.Error("登录页没有写在网页里的脚本，不用放行")
	}

	// 用到的文件都拿得到，包括按需加载的。登录页也用同一份样式和图标，所以不登录也能拿。
	seen := map[string]bool{}
	var follow func(body string)
	follow = func(body string) {
		for _, m := range regexp.MustCompile(`(?:/console/|["'`+"`"+`(](?:\./)?)(?:assets/)?([\w-]+-[\w-]{8}\.(?:js|css|svg))`).FindAllStringSubmatch(body, -1) {
			if name := m[1]; !seen[name] {
				seen[name] = true
				res, body := guest.get("/console/assets/" + name)
				if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Cache-Control"), "immutable") || res.Header.Get("Content-Type") == "" {
					t.Errorf("%s：%d %v", name, res.StatusCode, res.Header)
				}
				if strings.HasSuffix(name, ".js") {
					if res.Header.Get("Content-Type") != "text/javascript; charset=utf-8" {
						t.Errorf("%s：%s", name, res.Header.Get("Content-Type"))
					}
					follow(body)
				}
			}
		}
	}
	follow(login)
	if len(seen) != 3 {
		t.Errorf("登录页要有样式、图标和右边那幅图的脚本：%v", slices.Sorted(maps.Keys(seen)))
	}
	follow(shell)
	built, _ := fs.Glob(consoleFiles, "console/dist/client/assets/*")
	if len(seen) != len(built) {
		t.Errorf("用到%d个文件，编译出%d个", len(seen), len(built))
	}

	// 浏览器说能解压，就给压缩过的
	req, _ := http.NewRequest("GET", e.url+"/console/assets/"+slices.Sorted(maps.Keys(seen))[0], nil)
	_, plain := guest.send(req)
	req.Header.Set("Accept-Encoding", "gzip")
	res, zipped := guest.send(req)
	z, err := gzip.NewReader(strings.NewReader(zipped))
	if err != nil || res.Header.Get("Content-Encoding") != "gzip" {
		t.Fatal(err, res.Header)
	}
	if got, err := io.ReadAll(z); err != nil || string(got) != plain {
		t.Error("解压后要和原来一样", err)
	}
	for _, path := range []string{"/console/assets/../../web.go", "/console/assets/none.js", "/console/assets/", "/assets/app.js"} {
		if res, _ := guest.get(path); res.StatusCode == 200 {
			t.Errorf("%s：只能拿界面的文件", path)
		}
	}
}

// TestConsoleBuilt 核对随程序发布的界面是不是用现在的源码编译的。算法和 console/scripts/stamp.ts 一致。
func TestConsoleBuilt(t *testing.T) {
	const root = "console"
	files, _ := filepath.Glob("pages/*.html")
	for i, f := range files {
		files[i] = "../" + f
	}
	files = append(files, "package.json", "pnpm-lock.yaml", "vite.config.ts", "vite.gate.ts")
	filepath.WalkDir(root+"/src", func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			files = append(files, filepath.ToSlash(strings.TrimPrefix(p, root+string(filepath.Separator))))
		}
		return err
	})
	slices.Sort(files)
	sum := sha256.New()
	for _, f := range files {
		body, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(sum, "%s\x00%s\x00", f, body)
	}
	want, err := os.ReadFile(root + "/dist/source.sha256")
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sum.Sum(nil)); got != strings.TrimSpace(string(want)) {
		t.Error("管理界面的源码改过，但没有重新编译，请在 web/console 中运行 pnpm build")
	}
}

// TestClientIP 前面有反向代理时，按代理报上来的地址限流；用户自己写的地址不算数。
func TestClientIP(t *testing.T) {
	e := setup(t)
	e.cfg.IPHeader = "X-Forwarded-For"
	h, err := New(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	register := func(from ...string) int {
		r := httptest.NewRequest("POST", "/oauth/register", strings.NewReader(`{}`))
		r.Header["X-Forwarded-For"] = from
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	last := 0
	for i := range 40 { // 换着花样伪造，代理加的最后一个始终是 10.0.0.1
		last = register([][]string{
			{fmt.Sprintf("10.9.9.%d, 10.0.0.1", i)}, {fmt.Sprintf("10.9.9.%d", i), "10.0.0.1"}, {fmt.Sprintf("10.9.9.%d, 10.0.0.1:%d", i, 5000+i)},
		}[i%3]...)
	}
	if last != 429 {
		t.Errorf("同一个地址注册了 40 次，该被限流：%d", last)
	}
	if code := register("10.0.0.2"); code != 400 {
		t.Errorf("别的地址不该受影响：%d", code)
	}
	if code := register("fd00::1"); code != 400 {
		t.Errorf("IPv6：%d", code)
	}
}

// TestHTTPS 对外是 https 时，要让浏览器以后也只走 https；本机用 http 试用时不能这样。
func TestHTTPS(t *testing.T) {
	for _, secure := range []bool{true, false} {
		w := httptest.NewRecorder()
		(&console{secure: secure}).headers(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if got := w.Header().Get("Strict-Transport-Security"); (got != "") != secure {
			t.Errorf("secure=%v：%q", secure, got)
		}
	}
}
