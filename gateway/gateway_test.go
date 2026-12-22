package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fake 是一个假协议：记下每次调用，返回事先设好的结果。
type fake struct {
	mu     sync.Mutex
	calls  []Call
	result func(Call) (Result, error)
}

func (f *fake) Import(context.Context, Source) (Catalog, error) { return Catalog{}, nil }
func (f *fake) Compile(t Tool) (CallFunc, error) {
	if string(t.Binding) == `"broken"` {
		return nil, errors.New("binding 坏了")
	}
	return func(_ context.Context, c Call) (Result, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, c)
		if f.result != nil {
			return f.result(c)
		}
		return Result{JSON: c.Args}, nil
	}, nil
}
func (f *fake) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

const orderSchema = `{"type":"object","properties":{"id":{"type":"string"},"amount":{"type":"integer"},"tenant":{"type":"string"}},"required":["id","tenant"],"additionalProperties":false}`

func pub(name string, change func(*Published)) Published {
	p := Published{Tool: Tool{Name: name, Description: name, InputSchema: json.RawMessage(orderSchema), Protocol: "fake", Binding: json.RawMessage(`{}`)}}
	p.Fixed = map[string]json.RawMessage{"tenant": json.RawMessage(`"acme"`)}
	if change != nil {
		change(&p)
	}
	return p
}

type env struct {
	*Gateway
	url    string
	fake   *fake
	events *[]Event
	server string
}

// start 启动一个网关。令牌就是用户名；bob 只能用只读工具。
func start(t *testing.T, change func(*Config), tools ...Published) env {
	t.Helper()
	f, events, mu := &fake{}, &[]Event{}, &sync.Mutex{}
	cfg := Config{
		AuthServers: []string{"https://login.example.com"},
		Secret:      bytes.Repeat([]byte{7}, 32),
		Protocols:   map[string]Protocol{"fake": f},
		Verify: func(_ context.Context, token, resource string) (Caller, time.Time, error) {
			if token != "alice" && token != "bob" {
				return Caller{}, time.Time{}, errors.New("不认识")
			}
			return Caller{User: token, Agent: "test-agent"}, time.Now().Add(time.Hour), nil
		},
		Allow: func(c Caller) func(string, Published) bool {
			return func(_ string, p Published) bool { return c.User == "alice" || !p.Write }
		},
		Credentials: func(context.Context, Caller, string, Tool) (Credential, error) {
			return Credential{Header: http.Header{"Authorization": {"Bearer internal"}}}, nil
		},
		Audit: func(e Event) { mu.Lock(); defer mu.Unlock(); *events = append(*events, e) },
	}
	if change != nil {
		change(&cfg)
	}
	g, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Load(Release{Version: "1", Servers: []Server{{Slug: "orders", Tools: tools}}}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(g.Handler())
	t.Cleanup(srv.Close)
	g.cfg.BaseURL = srv.URL
	return env{g, srv.URL, f, events, "orders"}
}

type reply struct {
	status int
	header http.Header
	Result struct {
		ResultType string
		Tools      []struct {
			Name        string
			InputSchema map[string]any
		}
		Content       []struct{ Text string }
		Structured    map[string]any `json:"structuredContent"`
		IsError       bool
		RequestState  string
		InputRequests map[string]struct {
			Method string
			Params map[string]any
		}
		TTLMs      *int
		CacheScope string
	}
	Error *struct {
		Code    int
		Message string
		Data    json.RawMessage
	}
}

func (r reply) text() string {
	if len(r.Result.Content) == 0 {
		return ""
	}
	return r.Result.Content[0].Text
}

// send 按 2026-07-28 的报文格式手写一个请求，不用 SDK 客户端，免得它帮忙掩盖问题。
func (e env) send(t *testing.T, user, method string, params map[string]any, change func(http.Header, map[string]any)) reply {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientCapabilities": map[string]any{"elicitation": map[string]any{"form": map[string]any{}, "url": map[string]any{}}},
	}
	h := http.Header{
		"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"},
		"Mcp-Protocol-Version": {"2026-07-28"}, "Mcp-Method": {method}, "Authorization": {"Bearer " + user},
	}
	if name, ok := params["name"].(string); ok {
		h.Set("Mcp-Name", name)
	}
	if change != nil {
		change(h, params)
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest("POST", e.url+"/"+e.server+"/mcp", bytes.NewReader(body))
	req.Header = h
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if bytes.Contains(raw, []byte(`"content":null`)) {
		t.Errorf("content 只能是数组，严格的客户端不认 null：%s", raw)
	}
	out := reply{status: res.StatusCode, header: res.Header}
	json.Unmarshal(raw, &out)
	return out
}

func (e env) call(t *testing.T, user, name, args string, more ...map[string]any) reply {
	t.Helper()
	p := map[string]any{"name": name, "arguments": json.RawMessage(args)}
	for _, m := range more {
		for k, v := range m {
			p[k] = v
		}
	}
	return e.send(t, user, "tools/call", p, nil)
}

func TestWireRules(t *testing.T) {
	e := start(t, nil, pub("get_order", nil))
	meta := func(k string, v any) func(http.Header, map[string]any) {
		return func(h http.Header, p map[string]any) {
			p["_meta"].(map[string]any)["io.modelcontextprotocol/"+k] = v
			if k == "protocolVersion" {
				h.Set("Mcp-Protocol-Version", v.(string))
			}
		}
	}
	for _, c := range []struct {
		name, method string
		change       func(http.Header, map[string]any)
		status, code int
	}{
		{"正常", "server/discover", nil, 200, 0},
		{"请求头和正文的方法不一致", "tools/list", func(h http.Header, _ map[string]any) { h.Set("Mcp-Method", "tools/call") }, 400, -32020},
		{"缺少 Mcp-Method", "tools/list", func(h http.Header, _ map[string]any) { h.Del("Mcp-Method") }, 400, -32020},
		{"不支持的版本", "tools/list", meta("protocolVersion", "2099-01-01"), 400, -32022},
		{"不存在的方法", "no/such", nil, 404, -32601},
	} {
		r := e.send(t, "alice", c.method, nil, c.change)
		code := 0
		if r.Error != nil {
			code = r.Error.Code
		}
		if r.status != c.status || code != c.code {
			t.Errorf("%s：得到 %d/%d，应为 %d/%d", c.name, r.status, code, c.status, c.code)
		}
	}
	r := e.send(t, "alice", "tools/call", map[string]any{"name": "get_order", "arguments": map[string]any{"id": "1"}},
		func(h http.Header, _ map[string]any) { h.Set("Mcp-Name", "other") })
	if r.status != 400 || r.Error == nil || r.Error.Code != -32020 || e.fake.count() != 0 {
		t.Errorf("Mcp-Name 不一致应被拒绝，得到 %d %+v", r.status, r.Error)
	}
	other := e
	other.server = "nope"
	if r := other.send(t, "alice", "tools/list", nil, nil); r.status != 404 {
		t.Errorf("没有这个 MCP Server，应为 404，得到 %d", r.status)
	}
	list := e.send(t, "alice", "tools/list", nil, nil).Result
	if list.CacheScope != "private" || list.TTLMs == nil || *list.TTLMs == 0 || list.ResultType != "complete" {
		t.Errorf("列表的缓存设置不对：%+v", list)
	}
	req, _ := http.NewRequest("GET", e.url+"/orders/mcp", nil)
	req.Header.Set("Authorization", "Bearer alice")
	if res, _ := http.DefaultClient.Do(req); res.StatusCode != 405 {
		t.Errorf("GET 应为 405，得到 %d", res.StatusCode)
	}
}

func TestAuth(t *testing.T) {
	e := start(t, nil, pub("get_order", nil), pub("refund", func(p *Published) { p.Write = true }))
	r := e.send(t, "mallory", "tools/list", nil, nil)
	want := `resource_metadata="` + e.url + `/.well-known/oauth-protected-resource/orders/mcp"`
	if r.status != 401 || !strings.Contains(r.header.Get("Www-Authenticate"), want) {
		t.Errorf("无效令牌：%d %q", r.status, r.header.Get("Www-Authenticate"))
	}
	res, _ := http.Get(e.url + "/.well-known/oauth-protected-resource/orders/mcp")
	var prm struct {
		Resource string
		Servers  []string `json:"authorization_servers"`
	}
	json.NewDecoder(res.Body).Decode(&prm)
	if prm.Resource != e.url+"/orders/mcp" || len(prm.Servers) != 1 {
		t.Errorf("资源元数据不对：%+v", prm)
	}
	if a, b := e.send(t, "alice", "tools/list", nil, nil), e.send(t, "bob", "tools/list", nil, nil); len(a.Result.Tools) != 2 || len(b.Result.Tools) != 1 {
		t.Errorf("列表应因人而异：alice %d 个，bob %d 个", len(a.Result.Tools), len(b.Result.Tools))
	}
	hidden, missing := e.call(t, "bob", "refund", `{"id":"1"}`), e.call(t, "bob", "nothing", `{"id":"1"}`)
	if hidden.Error == nil || missing.Error == nil || hidden.Error.Code != missing.Error.Code ||
		strings.ReplaceAll(hidden.Error.Message, "refund", "X") != strings.ReplaceAll(missing.Error.Message, "nothing", "X") {
		t.Errorf("没权限和不存在应该看起来一样：%+v %+v", hidden.Error, missing.Error)
	}
	e.call(t, "alice", "get_order", `{"id":"1"}`)
	if got := e.fake.calls[0].Header; len(got["Authorization"]) != 1 || got.Get("Authorization") != "Bearer internal" {
		t.Errorf("后端收到的凭证不对：%v", got)
	}
}

func TestArguments(t *testing.T) {
	e := start(t, nil, pub("get_order", nil))
	props := e.send(t, "alice", "tools/list", nil, nil).Result.Tools[0].InputSchema["properties"].(map[string]any)
	if props["tenant"] != nil || props["id"] == nil {
		t.Errorf("固定参数应该隐藏：%v", props)
	}
	if r := e.call(t, "alice", "get_order", `{"id":"1","amount":9007199254740993}`); r.Result.IsError || r.text() != `{"amount":9007199254740993,"id":"1","tenant":"acme"}` {
		t.Errorf("固定参数没有注入，或大整数丢了精度：%s", r.text())
	}
	for _, bad := range []string{`{}`, `{"id":1}`, `{"id":"1","tenant":"other"}`} {
		if r := e.call(t, "alice", "get_order", bad); !r.Result.IsError || r.Error != nil {
			t.Errorf("%s 应该返回模型看得懂的错误，得到 %+v", bad, r)
		}
	}
	if e.fake.count() != 1 {
		t.Errorf("坏参数不该到后端，后端收到 %d 次", e.fake.count())
	}
}

func accept(state, action string) map[string]any {
	return map[string]any{"requestState": state, "inputResponses": map[string]any{"confirm": map[string]any{"action": action}}}
}

func TestConfirm(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]bool{} // 相当于多个副本共用的数据库
	shared := func(c *Config) {
		c.Once = func(_ context.Context, id string, _ time.Duration) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if seen[id] {
				return false, nil
			}
			seen[id] = true
			return true, nil
		}
		c.Allow = anyone
	}
	refund := pub("refund", func(p *Published) { p.Write, p.Confirm = true, ConfirmClient })
	a, b := start(t, shared, refund), start(t, shared, refund)
	const args = `{"id":"1","amount":5}`
	ask := func() string {
		r := a.call(t, "alice", "refund", args).Result
		q := r.InputRequests["confirm"]
		if r.ResultType != "input_required" || q.Method != "elicitation/create" || r.RequestState == "" {
			t.Fatalf("第一次应该先问用户：%+v", r)
		}
		if msg := fmt.Sprint(q.Params["message"]); !strings.Contains(msg, "\namount：5") || strings.Contains(msg, "acme") {
			t.Fatalf("确认内容应有参数、不含固定参数：%s", msg)
		}
		return r.RequestState
	}

	state := ask()
	if a.fake.count() != 0 {
		t.Fatal("还没确认就执行了")
	}
	if r := b.call(t, "alice", "refund", args, accept(state, "accept")); r.Result.IsError || b.fake.count() != 1 {
		t.Fatalf("换一个副本也应该能接着执行：%+v", r)
	}
	for name, r := range map[string]reply{
		"重放":   a.call(t, "alice", "refund", args, accept(state, "accept")),
		"改金额":  a.call(t, "alice", "refund", `{"id":"1","amount":500}`, accept(ask(), "accept")),
		"换人":   a.call(t, "bob", "refund", args, accept(ask(), "accept")),
		"伪造状态": a.call(t, "alice", "refund", args, accept("AAAA"+ask(), "accept")),
		"用户拒绝": a.call(t, "alice", "refund", args, accept(ask(), "decline")),
		"没带回答": a.call(t, "alice", "refund", args, map[string]any{"requestState": ask()}),
	} {
		if !r.Result.IsError {
			t.Errorf("%s 应该被拒绝：%+v", name, r)
		}
	}
	if a.fake.count() != 0 || b.fake.count() != 1 {
		t.Errorf("总共只该执行一次，实际 %d 次", a.fake.count()+b.fake.count())
	}
	r := a.send(t, "alice", "tools/call", map[string]any{"name": "refund", "arguments": json.RawMessage(args)}, func(_ http.Header, p map[string]any) {
		p["_meta"].(map[string]any)["io.modelcontextprotocol/clientCapabilities"] = map[string]any{}
	})
	if r.status != 400 || r.Error == nil || r.Error.Code != -32021 || !strings.Contains(string(r.Error.Data), "elicitation") {
		t.Errorf("客户端不支持提问时应报 -32021：%d %+v", r.status, r.Error)
	}
}

func TestConcurrentConfirmRunsOnce(t *testing.T) {
	e := start(t, nil, pub("refund", func(p *Published) { p.Write, p.Confirm = true, ConfirmClient }))
	state := e.call(t, "alice", "refund", `{"id":"1"}`).Result.RequestState
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { e.call(t, "alice", "refund", `{"id":"1"}`, accept(state, "accept")) })
	}
	wg.Wait()
	if e.fake.count() != 1 {
		t.Errorf("同一次确认执行了 %d 次", e.fake.count())
	}
}

func TestExpiredState(t *testing.T) {
	e := start(t, nil, pub("get_order", nil))
	sealed := e.seal(state{User: "alice"})
	if _, err := e.unseal(sealed, state{User: "alice"}); err != nil {
		t.Fatal(err)
	}
	old, _ := json.Marshal(state{User: "alice", Expires: time.Now().Add(-time.Second).Unix()})
	raw := e.aead.Seal(nil, nil, old, nil)
	if _, err := e.unseal(encode(raw), state{User: "alice"}); err == nil {
		t.Error("过期的状态应该被拒绝")
	}
}

func TestReload(t *testing.T) {
	e := start(t, nil, pub("a", nil), pub("b", nil))
	err := e.Load(Release{Version: "2", Servers: []Server{{Slug: "orders", Tools: []Published{
		pub("a", func(p *Published) { p.Description = "新的 a" }),
		pub("b", func(p *Published) { p.Binding = json.RawMessage(`"broken"`) }),
		pub("c", func(p *Published) { p.InputSchema = json.RawMessage(`{"type":"string"}`) }),
	}}}})
	if err == nil || !strings.Contains(err.Error(), "orders/b") || !strings.Contains(err.Error(), "orders/c") {
		t.Errorf("坏工具要报出来：%v", err)
	}
	if n := len(e.send(t, "alice", "tools/list", nil, nil).Result.Tools); n != 2 {
		t.Errorf("a 用新版，b 沿用旧版，c 没有旧版所以不出现；应有 2 个，得到 %d 个", n)
	}
	if r := e.call(t, "alice", "b", `{"id":"1"}`); r.Result.IsError || r.Error != nil {
		t.Errorf("b 的旧版本应该还能用：%+v", r)
	}
}

// TestReloadOnlyChanged 只重新编译换了版本的 MCP Server，调用日志里记的是 MCP Server 自己的版本。
func TestReloadOnlyChanged(t *testing.T) {
	e := start(t, nil)
	load := func(servers ...Server) error { return e.Load(Release{Version: "x", Servers: servers}) }
	built := func(slug string) *server { return e.current.Load().servers[slug] }
	orders := Server{ID: 7, Version: 3, Slug: "orders", Tools: []Published{pub("a", nil)}}
	broken := Server{ID: 8, Version: 1, Slug: "other", Tools: []Published{pub("b", func(p *Published) { p.Binding = json.RawMessage(`"broken"`) })}}
	if err := load(orders, broken); err == nil {
		t.Fatal("坏工具要报出来")
	}
	a, b := built("orders"), built("other")
	if err := load(orders, broken); err == nil || built("orders") != a || built("other") == b {
		t.Errorf("没变的直接沿用；有坏工具的要重试一次，不然就没人知道它还坏着：%v", err)
	}
	if e.call(t, "alice", "a", `{"id":"1"}`); (*e.events)[0].Version != 3 {
		t.Errorf("%+v", *e.events)
	}
	orders.ID, orders.Version = 9, 4
	if err := load(orders); err != nil || built("orders") == a || built("other") != nil {
		t.Errorf("换了版本要重新编译，下线的要去掉：%v", err)
	}
}

func TestResults(t *testing.T) {
	big := json.RawMessage(`{"items":[{"id":1,"note":"` + strings.Repeat("x", 200<<10) + `"}],"total":1}`)
	pick := func(p *Published) { p.Select = true }
	write := func(p *Published) { p.Select, p.Write = true, true }
	e := start(t, nil, pub("read", pick), pub("write", write))
	e.fake.result = func(Call) (Result, error) { return Result{JSON: big}, nil }
	if r := e.call(t, "alice", "read", `{"id":"1","_fields":["items.id","total"]}`); r.text() != `{"items":[{"id":1}],"total":1}` {
		t.Errorf("裁剪不对：%.200s", r.text())
	}
	if _, ok := e.fake.calls[0].Args, strings.Contains(string(e.fake.calls[0].Args), fieldsArg); ok {
		t.Error("_fields 不该传给后端")
	}
	if r := e.call(t, "alice", "read", `{"id":"1","_fields":["nope"]}`); !r.Result.IsError || !strings.Contains(r.text(), "items、total") {
		t.Errorf("字段写错时应告诉模型有哪些字段：%s", r.text())
	}
	if r := e.call(t, "alice", "read", `{"id":"1"}`); !r.Result.IsError || !strings.Contains(r.text(), fieldsArg) {
		t.Errorf("太大时应提示用 _fields：%.200s", r.text())
	}
	for _, args := range []string{`{"id":"1"}`, `{"id":"1","_fields":["nope"]}`} {
		if r := e.call(t, "alice", "write", args); r.Result.IsError || !strings.Contains(r.text(), "已执行成功") {
			t.Errorf("写操作已经成功，不能报错引模型重试：%.200s", r.text())
		}
	}
	e.fake.result = func(Call) (Result, error) { return Result{}, errors.New("dial tcp 10.0.0.8:80: refused") }
	if r := e.call(t, "alice", "write", `{"id":"1"}`); !r.Result.IsError || !strings.Contains(r.text(), "可能已执行") || strings.Contains(r.text(), "10.0.0.8") {
		t.Errorf("故障信息不对：%s", r.text())
	}
	if last := (*e.events)[len(*e.events)-1]; last.Outcome != "failed" || !strings.Contains(last.Detail, "10.0.0.8") {
		t.Errorf("故障细节应该进审计：%+v", last)
	}
}

func TestLogin(t *testing.T) {
	const page = "https://gateway.example.com/connect/github"
	var ready atomic.Bool
	e := start(t, func(c *Config) {
		c.UserWait = 1500 * time.Millisecond
		c.Credentials = func(context.Context, Caller, string, Tool) (Credential, error) {
			if !ready.Load() {
				return Credential{}, &NeedsLogin{URL: page}
			}
			return Credential{}, nil
		}
	}, pub("get_order", nil))
	retry := func(action string) reply {
		return e.call(t, "alice", "get_order", `{"id":"1"}`, map[string]any{"inputResponses": map[string]any{"login": map[string]any{"action": action}}})
	}
	asks := func(r reply) bool {
		q := r.Result.InputRequests["login"]
		return q.Method == "elicitation/create" && q.Params["mode"] == "url" && q.Params["url"] == page && q.Params["message"] != nil
	}
	if r := e.call(t, "alice", "get_order", `{"id":"1"}`); !asks(r) {
		t.Fatalf("应该让用户去授权：%+v", r)
	}
	if r := retry("decline"); !r.Result.IsError {
		t.Errorf("用户拒绝授权：%+v", r)
	}
	if r := retry("accept"); !asks(r) || e.fake.count() != 0 {
		t.Errorf("等了还没授权完，应该再问一次：%+v", r)
	}
	time.AfterFunc(600*time.Millisecond, func() { ready.Store(true) })
	if r := retry("accept"); r.Result.IsError || asks(r) || e.fake.count() != 1 {
		t.Errorf("等待期间授权完成，应该直接继续：%+v", r)
	}
}

// bearer 给 SDK 客户端加上令牌。
type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func (e env) connect(t *testing.T, version string, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, opts).Connect(t.Context(),
		&mcp.StreamableClientTransport{Endpoint: e.url + "/orders/mcp", HTTPClient: &http.Client{Transport: bearer("alice")}, DisableStandaloneSSE: true},
		&mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func TestOfficialClient(t *testing.T) {
	refund := pub("refund", func(p *Published) { p.Write, p.Confirm = true, ConfirmClient })
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			e, asked := start(t, nil, pub("get_order", nil), refund), 0
			cs := e.connect(t, version, &mcp.ClientOptions{ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				asked++
				return &mcp.ElicitResult{Action: "accept"}, nil
			}})
			if got := cs.InitializeResult().ProtocolVersion; got != version {
				t.Fatalf("协商出 %s", got)
			}
			list, err := cs.ListTools(t.Context(), nil)
			if err != nil || len(list.Tools) != 2 {
				t.Fatalf("列表：%v %v", list, err)
			}
			args := map[string]any{"id": "1"}
			if res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_order", Arguments: args}); err != nil || res.IsError {
				t.Errorf("只读工具应该能用：%+v %v", res, err)
			}
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "refund", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			if isNew := version >= specVersion; res.IsError == isNew || asked != map[bool]int{true: 1, false: 0}[isNew] {
				t.Errorf("新客户端应问一次再执行，旧客户端应拒绝；asked=%d %+v", asked, res)
			}
		})
	}
}

func TestNamer(t *testing.T) {
	name := Namer()
	for in, want := range map[string]string{"get_/{start_date}..{end_date}": "get_start_date_end_date", "a.b": "a_b"} {
		if got := name(in); got != want {
			t.Errorf("%s → %s，应为 %s", in, got, want)
		}
	}
	if a, b := name(strings.Repeat("x", 80)), name(strings.Repeat("x", 90)); len(a) != 64 || len(b) != 64 || a == b || !validName(b) {
		t.Errorf("长名字要截断且不重复：%s %s", a, b)
	}
}

// TestOddSchemas 用各种少见的写法检查：合法的要能用，不合格的只报错，不能让网关崩溃。
func TestOddSchemas(t *testing.T) {
	for schema, ok := range map[string]bool{
		`{"type":"object","properties":{"x":true}}`:                                                                                                                 true,
		`{"type":"object","properties":{"x":{"type":"string","pattern":"^(?!a)"}}}`:                                                                                 true, // Go 不支持的正则
		`{"type":"object","properties":{"x-mcp-header":{"type":"string"}}}`:                                                                                         true, // 参数恰好叫这个名字
		`{"type":"object","properties":{"x":{"type":"object","x-mcp-header":"Region"}}}`:                                                                            true, // 标注会去掉
		`{"$schema":"http://json-schema.org/draft-07/schema#","type":"object","properties":{"x":{"$ref":"#/definitions/y"}},"definitions":{"y":{"type":"string"}}}`: true,
		`{"type":"object","properties":{"x":{"type":"string","x-mcp-header":5}}}`:                                                                                   false,
		`{"type":"object","properties":{"x":{"$ref":"https://example.com/x.json"}}}`:                                                                                false,
		`{"type":"array"}`: false,
		`not json`:         false,
	} {
		e := start(t, nil)
		err := e.Load(Release{Version: "2", Servers: []Server{{Slug: "orders", Tools: []Published{
			pub("odd", func(p *Published) { p.InputSchema, p.Fixed = json.RawMessage(schema), nil }), pub("good", nil),
		}}}})
		if (err == nil) != ok {
			t.Errorf("%s：%v", schema, err)
		}
		if r := e.call(t, "alice", "good", `{"id":"1"}`); r.Result.IsError || r.Error != nil {
			t.Errorf("%s 影响了别的工具：%+v", schema, r)
		}
	}
}

func TestUpstreamKeysDoNotClash(t *testing.T) {
	e := start(t, nil, pub("ask", nil))
	e.fake.result = func(c Call) (Result, error) {
		if a, _ := c.InputResponses["login"].(*mcp.ElicitResult); a != nil {
			return Result{MCP: &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: a.Action + " " + c.RequestState}}}}, nil
		}
		return Result{MCP: &mcp.CallToolResult{RequestState: "upstream-1", InputRequests: mcp.InputRequestMap{
			"login": &mcp.ElicitParams{Mode: "form", Message: "上游自己的问题", RequestedSchema: json.RawMessage(`{"type":"object","properties":{}}`)}}}}, nil
	}
	first := e.call(t, "alice", "ask", `{"id":"1"}`).Result
	if first.RequestState == "" || strings.Contains(first.RequestState, "upstream-1") {
		t.Fatalf("上游的状态应该包在网关的密文里：%+v", first)
	}
	r := e.call(t, "alice", "ask", `{"id":"1"}`, map[string]any{"requestState": first.RequestState, "inputResponses": map[string]any{"login": map[string]any{"action": "decline"}}})
	if r.text() != "decline upstream-1" {
		t.Errorf("用户的回答和上游的状态应该原样转给上游，得到 %q", r.text())
	}
}

func TestPanicIsContained(t *testing.T) {
	e := start(t, nil, pub("write", func(p *Published) { p.Write = true }))
	e.fake.result = func(Call) (Result, error) { panic("适配器有 bug") }
	if r := e.call(t, "alice", "write", `{"id":"1"}`); !r.Result.IsError || !strings.Contains(r.text(), "可能已执行") || strings.Contains(r.text(), "bug") {
		t.Errorf("应该当成故障：%+v", r)
	}
	if last := (*e.events)[len(*e.events)-1]; last.Outcome != "failed" || !strings.Contains(last.Detail, "适配器有 bug") {
		t.Errorf("审计里应该有原因：%+v", last)
	}
}

func TestAuditWhenClientCannotConfirm(t *testing.T) {
	e := start(t, nil, pub("refund", func(p *Published) { p.Confirm = ConfirmClient }))
	e.send(t, "alice", "tools/call", map[string]any{"name": "refund", "arguments": map[string]any{"id": "1"}}, func(_ http.Header, p map[string]any) {
		p["_meta"].(map[string]any)["io.modelcontextprotocol/clientCapabilities"] = map[string]any{}
	})
	if got := (*e.events)[0].Outcome; got != "invalid" {
		t.Errorf("没有问成，不该记成 %q", got)
	}
}

// TestChain 几个智能体接力时，记录里要写全经过了谁；独立运行的智能体没有人可问，不能替人确认。
func TestChain(t *testing.T) {
	callers := map[string]Caller{
		"direct":  {ID: 1, User: "alice", Agent: "@helper"},
		"through": {ID: 1, User: "alice", Agent: "@helper", Via: []string{"@planner"}},
		"alone":   {User: "@nightly", Agent: "@nightly"},
	}
	e := start(t, func(c *Config) {
		c.Verify = func(_ context.Context, token, _ string) (Caller, time.Time, error) {
			return callers[token], time.Now().Add(time.Hour), nil
		}
		c.Allow = anyone
		c.Credentials = func(_ context.Context, c Caller, _ string, t Tool) (Credential, error) {
			if t.Name == "personal" && c.Alone() {
				return Credential{}, fmt.Errorf("凭证：%w", ErrNoUser)
			}
			return Credential{}, nil
		}
	}, pub("read", nil), pub("personal", nil), pub("refund", func(p *Published) { p.Write, p.Confirm = true, ConfirmClient }))

	if r := e.call(t, "through", "read", `{"id":"1"}`); r.Result.IsError || !slices.Equal(last(e).Via, []string{"@planner"}) || last(e).Agent != "@helper" || last(e).User != "alice" {
		t.Errorf("%s %+v", r.text(), last(e))
	}
	if got := e.fake.calls[0].Caller; !slices.Equal(got.Via, []string{"@planner"}) {
		t.Errorf("服务也要知道经过了谁：%+v", got)
	}

	ask := e.call(t, "through", "refund", `{"id":"1"}`)
	if ask.Result.RequestState == "" {
		t.Fatalf("应该先问用户：%+v", ask)
	}
	if r := e.call(t, "direct", "refund", `{"id":"1"}`, accept(ask.Result.RequestState, "accept")); !r.Result.IsError || e.fake.count() != 1 {
		t.Errorf("用户同意的是另一条链，不能拿来用：%+v", r)
	}

	for tool, want := range map[string]string{"refund": "需用户确认", "personal": "需用户授权"} {
		if r := e.call(t, "alone", tool, `{"id":"1"}`); !r.Result.IsError || !strings.Contains(r.text(), want) || last(e).Outcome != "invalid" || e.fake.count() != 1 {
			t.Errorf("%s：%s %+v", tool, r.text(), last(e))
		}
	}
	if r := e.call(t, "alone", "read", `{"id":"1"}`); r.Result.IsError || last(e).User != "@nightly" {
		t.Errorf("不用问人的，独立运行也能用：%s", r.text())
	}

	if a := callers["through"].Actor(); a.Sub != "@helper" || a.Act.Sub != "@planner" || !slices.Equal(a.Chain(), []string{"@planner", "@helper"}) {
		t.Errorf("%+v", a)
	}
	if a := (Caller{User: "alice"}).Actor(); a != nil {
		t.Errorf("不知道是谁，就不要写：%+v", a)
	}
}

func anyone(Caller) func(string, Published) bool { return func(string, Published) bool { return true } }
func nobody(Caller) func(string, Published) bool {
	return func(string, Published) bool { return false }
}
