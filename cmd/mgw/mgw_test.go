package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp-gateway/store/storetest"
)

func TestMain(m *testing.M) {
	if os.Getenv("MGW_TEST_MAIN") != "" { // 测试把自己当成 mgw 来运行，不用另外编译
		main()
		os.Exit(0)
	}
	storetest.Main(m)
}

// runner 在进程里运行命令。每个有自己的目录，不碰用户的。
type runner struct {
	*testing.T
	home   string
	env    map[string]string
	in     string
	pipe   io.Reader // 不为空时代替 in，可以边运行边输入
	typed  bool      // 有人在终端前
	browse func(link string) error
}

func newRunner(t *testing.T) *runner {
	return &runner{T: t, home: t.TempDir(), env: map[string]string{}, browse: func(link string) error {
		t.Errorf("不该打开浏览器：%s", link)
		return errors.New("没有浏览器")
	}}
}

// run 返回标准输出、错误和退出码。
func (r *runner) run(args ...string) (out, problem string, code int) {
	r.Helper()
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	var o, e bytes.Buffer
	var in io.Reader = strings.NewReader(r.in)
	if r.pipe != nil {
		in = r.pipe
	}
	a := &app{in: bufio.NewReader(in), out: &o, err: &e, terminal: r.typed,
		env: func(k string) string { return r.env[k] }, home: r.home, browse: r.browse, http: newClient()}
	err := a.run(ctx, args)
	if err != nil {
		code = codeFailed
		if f := (*failure)(nil); errors.As(err, &f) {
			code = f.code
		}
		e.WriteString(err.Error())
	}
	return o.String(), e.String(), code
}

// want 运行命令，核对退出码和输出里要有的内容，返回全部输出。
func (r *runner) want(code int, parts []string, args ...string) string {
	r.Helper()
	out, problem, got := r.run(args...)
	if got != code {
		r.Fatalf("%v 的退出码是 %d，应为 %d\n%s\n%s", args, got, code, out, problem)
	}
	for _, p := range parts {
		if !strings.Contains(out+problem, p) {
			r.Errorf("%v 的输出里没有 %q：\n%s\n%s", args, p, out, problem)
		}
	}
	return out + problem
}

// fake 是一个假网关：令牌只认最新的那个，工具原样返回收到的参数。
type fake struct {
	*httptest.Server
	mu        sync.Mutex
	access    string
	refresh   string
	refreshed atomic.Int32
	status    atomic.Int32 // 不为零时，全部请求都返回它
	reply     func(req *mcp.CallToolRequest, args json.RawMessage) *mcp.CallToolResult
}

const echoSchema = `{"type":"object","additionalProperties":false,"required":["id"],"properties":{
	"id":{"type":"integer","description":"编号。"},
	"tags":{"type":"array","items":{"type":"string"}},
	"body":{"$ref":"#/$defs/body"},
	"_fields":{"type":"array","items":{"type":"string"},"description":"仅返回这些字段。可用字段：id、body.note。"}},
	"$defs":{"body":{"type":"object","required":["note"],"properties":{"note":{"type":"string"},"urgent":{"type":"boolean","default":false}}}}}`

func newFake(t *testing.T) *fake {
	f := &fake{access: "first", refresh: "r0"}
	text := func(s string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
	}
	f.reply = func(_ *mcp.CallToolRequest, args json.RawMessage) *mcp.CallToolResult { return text(string(args)) }
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	object := json.RawMessage(`{"type":"object"}`)
	srv.AddTool(&mcp.Tool{Name: "search_tools", InputSchema: object}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			Server        string
			Limit, Offset int
		}
		json.Unmarshal(req.Params.Arguments, &in)
		if in.Server == "" {
			return text(`{"servers":[{"server":"test","instructions":"测试用","tools":120}]}`), nil
		}
		const all = 120
		var page []string
		for i := in.Offset; i < min(all, in.Offset+in.Limit); i++ {
			page = append(page, fmt.Sprintf(`{"server":"test","name":"tool%03d"}`, i))
		}
		return text(fmt.Sprintf(`{"tools":[%s],"more":%d,"instructions":"测试用"}`, strings.Join(page, ","), max(0, all-in.Offset-in.Limit))), nil
	})
	srv.AddTool(&mcp.Tool{Name: "get_tool", InputSchema: object}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return text(`{"server":"test","name":"echo","description":"原样返回。","write":true,"inputSchema":` + echoSchema + `}`), nil
	})
	srv.AddTool(&mcp.Tool{Name: "call_tool", InputSchema: object}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct{ Arguments json.RawMessage }
		json.Unmarshal(req.Params.Arguments, &in)
		return f.reply(req, in.Arguments), nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true})
	mux := http.NewServeMux()
	mux.HandleFunc("/all/mcp", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		ok := r.Header.Get("Authorization") == "Bearer "+f.access
		f.mu.Unlock()
		if status := int(f.status.Load()); status != 0 {
			w.WriteHeader(status)
		} else if !ok {
			w.WriteHeader(401)
		} else {
			handler.ServeHTTP(w, r)
		}
	})
	mux.HandleFunc("/oauth/userinfo", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		ok := r.Header.Get("Authorization") == "Bearer "+f.access
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status := int(f.status.Load()); status != 0 {
			w.WriteHeader(status)
		} else if !ok {
			w.WriteHeader(401)
		} else {
			io.WriteString(w, `{"sub":"vic","expires_at":"2027-01-22T08:00:00Z"}`)
		}
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond) // 让几个进程撞在一起
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.FormValue("refresh_token") != f.refresh { // 续期令牌只能用一次
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		f.refreshed.Add(1)
		f.access, f.refresh = "next"+f.refresh, "n"+f.refresh
		json.NewEncoder(w).Encode(map[string]any{"access_token": f.access, "refresh_token": f.refresh, "expires_in": 3600})
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

// signedIn 返回一个已经登录假网关的 runner。
func (f *fake) signedIn(t *testing.T, expires time.Duration) *runner {
	r := newRunner(t)
	l := &login{URL: f.URL, TokenURL: f.URL + "/token", Access: "first", Refresh: "r0", Expires: time.Now().Add(expires)}
	if err := (&app{home: r.home}).save(l); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestConvert(t *testing.T) {
	root, err := parseSchema([]byte(`{"type":"object","additionalProperties":false,"properties":{
		"n":{"type":"integer"},"x":{"type":"number"},"b":{"type":"boolean"},"s":{"type":"string"},"any":{},
		"list":{"type":"array","items":{"type":"integer"}},"names":{"type":"array","items":{"type":"string"}},
		"maybe":{"anyOf":[{"type":"integer"},{"type":"null"}]},"either":{"type":["integer","string"]},"level":{"enum":[1,2]},
		"map":{"type":"object","additionalProperties":{"type":"integer"}},"a.b":{"type":"integer"},
		"body":{"$ref":"#/$defs/body"}},
		"$defs":{"body":{"allOf":[{"type":"object","properties":{"note":{"type":"string"}}},{"type":"object","properties":{"in":{"$ref":"#/$defs/body"},"n":{"type":"integer"}}}]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pairs []string
		want  string // 以「错」开头的是报错里要有的内容
	}{
		{[]string{"n=9007199254740993"}, `{"n":9007199254740993}`},
		{[]string{"n=123456789012345678901234567890"}, `{"n":123456789012345678901234567890}`},
		{[]string{"n=1.5"}, "错n 需为整数"},
		{[]string{"n="}, "错n 需为整数"},
		{[]string{"n=007"}, "错n 需为整数"},
		{[]string{"x=1.50"}, `{"x":1.50}`},
		{[]string{"b=true"}, `{"b":true}`},
		{[]string{"b=yes"}, "错b 需为 true 或 false"},
		{[]string{"s=123"}, `{"s":"123"}`},
		{[]string{"s=a=b <c>"}, `{"s":"a=b <c>"}`},
		{[]string{"s="}, `{"s":""}`},
		{[]string{"any=1"}, `{"any":1}`},
		{[]string{"any=文字"}, `{"any":"文字"}`},
		{[]string{"list=1, 2"}, `{"list":[1,2]}`},
		{[]string{"list=[1,2]"}, `{"list":[1,2]}`},
		{[]string{"list=1", "list=2"}, `{"list":[1,2]}`},
		{[]string{"list="}, `{"list":[]}`},
		{[]string{"list=1,x"}, "错需为整数"},
		{[]string{"names=1,b"}, `{"names":["1","b"]}`},
		{[]string{"maybe=null"}, `{"maybe":null}`},
		{[]string{"maybe=3"}, `{"maybe":3}`},
		{[]string{"maybe=x"}, "错需为整数、null"},
		{[]string{"either=3"}, `{"either":3}`},
		{[]string{"either=x"}, `{"either":"x"}`},
		{[]string{"level=2"}, `{"level":2}`},
		{[]string{"map.k=1"}, `{"map":{"k":1}}`},
		{[]string{`map={"k":1}`}, `{"map":{"k":1}}`},
		{[]string{"map=k"}, "错需为 JSON 对象"},
		{[]string{"a.b=1"}, `{"a.b":1}`},
		{[]string{"body.note=1", "body.in.n=2"}, `{"body":{"in":{"n":2},"note":"1"}}`},
		{[]string{"nmae=1"}, "错没有 nmae 参数"},
		{[]string{"n.x=1"}, "错没有 n.x 参数"},
	} {
		args := map[string]any{}
		var err error
		for _, p := range c.pairs {
			name, value, _ := strings.Cut(p, "=")
			err = errors.Join(err, root.assign(args, name, value))
		}
		if part, bad := strings.CutPrefix(c.want, "错"); bad {
			if err == nil || !strings.Contains(err.Error(), part) {
				t.Errorf("%v：%v，应提到 %s", c.pairs, err, part)
			}
		} else if got := encode(args); err != nil || got != c.want {
			t.Errorf("%v：%s，%v，应为 %s", c.pairs, got, err, c.want)
		}
	}
}

func TestShow(t *testing.T) {
	f := newFake(t)
	got := f.signedIn(t, time.Hour).want(0, nil, "show", "test/echo")
	want := `test/echo（写操作）
原样返回。

参数：
  id：integer，必填。编号
  body.note：string，填写 body 时必填
  body.urgent：boolean，选填。默认为false
  tags：string[]，选填

可使用 --fields 仅返回需要的字段。可用字段：id、body.note

调用：mgw call test/echo id=...
`
	if got != want {
		t.Errorf("得到：\n%s\n应为：\n%s", got, want)
	}
	root, _ := parseSchema([]byte(`{"properties":{"a":{"type":"array","items":{"type":"object","required":["x"],"properties":{"x":{"enum":["p","q"]},"y":{"type":"array","items":{"type":["integer","null"]}}}}},"self":{"$ref":"#"}}}`))
	if got := root.params()[0].kind; got != `{x: "p" | "q", y?: (integer | null)[]}[]` {
		t.Errorf("数组的写法：%s", got)
	}
}

// TestListPages MCP Server 里工具多的时候，要一页一页取完，一个不漏。
func TestListPages(t *testing.T) {
	r := newFake(t).signedIn(t, time.Hour)
	out := r.want(0, []string{"测试用\n\ntest/tool000\n", "test/tool119\n"}, "list", "test")
	if n := strings.Count(out, "test/tool"); n != 120 {
		t.Errorf("应该有120个，得到%d个", n)
	}
	if strings.Count(out, "测试用") != 1 {
		t.Error("说明只写一遍")
	}
}

func TestCall(t *testing.T) {
	f := newFake(t)
	r := f.signedIn(t, time.Hour)
	file := filepath.Join(t.TempDir(), "args.json")
	os.WriteFile(file, []byte(`{"id": 9007199254740993, "body": {"note": "n"}}`), 0o600)

	if got := r.want(0, nil, "call", "test/echo", "id=9007199254740993", "body.note=你好", "--fields", "id, body.note"); got != `{"_fields":["id","body.note"],"body":{"note":"你好"},"id":9007199254740993}`+"\n" {
		t.Errorf("参数变了：%s", got)
	}
	r.want(0, []string{"9007199254740993"}, "call", "test/echo", "--json", "@"+file)
	r.in = `{"id":9007199254740995}`
	r.want(0, []string{"9007199254740995"}, "call", "--json", "-", "test/echo")

	r.want(codeUsage, []string{"没有 idd 参数"}, "call", "test/echo", "idd=1")
	r.want(codeUsage, []string{"请填写参数 id"}, "call", "test/echo")
	r.want(codeUsage, []string{"请填写参数 body.note、id"}, "call", "test/echo", "--json", `{"body":{}}`)
	r.want(codeUsage, []string{"需写成 名称=值"}, "call", "test/echo", "1")
	r.want(codeUsage, []string{"不能同时使用"}, "call", "test/echo", "id=1", "--json", "{}")
	r.want(codeUsage, []string{"需为 JSON 对象"}, "call", "test/echo", "--json", "[1]")
	r.want(codeUsage, []string{"无法读取参数"}, "call", "test/echo", "--json", "@"+file+".none")
	r.want(codeUsage, []string{"工具的格式"}, "call", "echo")

	f.reply = func(*mcp.CallToolRequest, json.RawMessage) *mcp.CallToolResult {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "订单不存在"}}}
	}
	out, problem, code := r.run("call", "test/echo", "id=1")
	if out != "" || problem != "订单不存在" || code != codeFailed {
		t.Errorf("工具报错要写到标准错误：%q %q %d", out, problem, code)
	}
	f.reply = func(*mcp.CallToolRequest, json.RawMessage) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: []byte("图片内容"), MIMEType: "image/png"}}}
	}
	t.Setenv("TMPDIR", t.TempDir())
	path := saved(t, r.want(0, []string{"image/png，12字节"}, "call", "test/echo", "id=1"))
	if raw, _ := os.ReadFile(path); string(raw) != "图片内容" || filepath.Ext(path) != ".png" {
		t.Errorf("图片没有存对：%s %q", path, raw)
	}
}

func saved(t *testing.T, out string) string {
	t.Helper()
	_, rest, _ := strings.Cut(out, "已保存至 ")
	path, _, ok := strings.Cut(rest, "（")
	if !ok {
		t.Fatalf("没有给出路径：%s", out)
	}
	return path
}

func TestBigResult(t *testing.T) {
	var orders []map[string]any
	for i := range 300 {
		orders = append(orders, map[string]any{"id": json.Number("9007199254740993"), "buyer": strings.Repeat("长", 80), "items": []any{map[string]any{"sku": i}}})
	}
	big := encode(map[string]any{"total": 300, "orders": orders, "next": nil})
	t.Setenv("TMPDIR", t.TempDir())
	print := func(text, path string, raw bool) string {
		var out bytes.Buffer
		if err := (&app{out: &out}).print(text, path, raw); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	out := print(big, "", false)
	if len(out) > 1000 || strings.Contains(out, strings.Repeat("长", 41)) {
		t.Errorf("概要太长：%s", out)
	}
	for _, part := range []string{"KB）", "total：300", "next：null", "orders：[300条，第一条为 {buyer: \"长", "id: 9007199254740993", "items: [1条，第一条为 {1个字段}]"} {
		if !strings.Contains(out, part) {
			t.Errorf("概要里没有 %q：%s", part, out)
		}
	}
	path := saved(t, out)
	raw, _ := os.ReadFile(path)
	var kept struct{ Orders []struct{ ID json.Number } }
	if err := json.Unmarshal(raw, &kept); err != nil || len(kept.Orders) != 300 || kept.Orders[299].ID != "9007199254740993" {
		t.Errorf("文件里的内容不对：%v", err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("别人也能读：%v", info.Mode())
	}

	if print(big, "", true) != big+"\n" {
		t.Error("--raw 要原样输出")
	}
	if print("短", "", false) != "短\n" {
		t.Error("小的要直接输出")
	}
	own := filepath.Join(t.TempDir(), "out.json")
	print(`{"b":1,"a":2}`, own, true)
	if raw, _ := os.ReadFile(own); string(raw) != `{"b":1,"a":2}` {
		t.Errorf("--raw 存的也要是原样：%s", raw)
	}
	if out := print(strings.Repeat("一行\n", 3000), "", false); !strings.Contains(out, "共3000行") || len(out) > 1000 {
		t.Errorf("文字的概要：%s", out)
	}
	if out := outline([]any{}); out != "  [0条]\n" {
		t.Errorf("空数组：%q", out)
	}
	var b bytes.Buffer
	if err := (&app{out: &b}).print("结果", filepath.Join(own, "x"), false); err == nil || !strings.Contains(b.String(), "结果") || !strings.Contains(err.Error(), "调用成功") {
		t.Errorf("存不下时也要给出结果：%v %s", err, b.String())
	}
}

func TestAsk(t *testing.T) {
	f := newFake(t)
	asked := 0
	var answer *mcp.ElicitResult
	question := &mcp.ElicitParams{Mode: "form", Message: "允许执行？\x1b[2J", RequestedSchema: json.RawMessage(`{"type":"object","required":["n"],"properties":{"n":{"type":"integer","title":"数量"}}}`)}
	f.reply = func(req *mcp.CallToolRequest, _ json.RawMessage) *mcp.CallToolResult {
		if got, _ := req.Params.InputResponses["q"].(*mcp.ElicitResult); got != nil {
			if answer = got; asked > 1 || question.Mode == "form" {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "完成"}}}
			}
		}
		asked++
		return &mcp.CallToolResult{RequestState: "s", InputRequests: mcp.InputRequestMap{"q": question}}
	}
	r := f.signedIn(t, time.Hour)
	r.typed, r.in = true, "x\n3\ny\n"
	if out := r.want(0, []string{"需为整数", "完成"}, "call", "test/echo", "id=1"); strings.Contains(out, "\x1b") {
		t.Error("控制字符要去掉")
	}
	if answer.Action != "accept" || encode(answer.Content) != `{"n":3}` {
		t.Errorf("回答不对：%+v", answer)
	}
	for _, in := range []string{"3\n\n", "3\nn\n", "3\n", ""} { // 直接回车、拒绝、没有回答，都不算允许
		r.in = in
		if r.want(0, nil, "call", "test/echo", "id=1"); answer.Action != "decline" {
			t.Errorf("%q 不该算允许", in)
		}
	}

	question = &mcp.ElicitParams{Mode: "url", Message: "请授权", URL: "https://third.example.com/auth?x=1"}
	r.typed = false
	r.want(codeUser, []string{"请授权", question.URL, "相同的参数再次运行"}, "call", "test/echo", "id=1")
	opened := 0
	asked, r.typed, r.in = 0, true, "\n"
	r.browse = func(link string) error { opened++; return nil }
	r.want(0, []string{"完成"}, "call", "test/echo", "id=1")
	if asked != 2 || opened != 1 {
		t.Errorf("同一个网页只打开一次，还没处理完就接着等：问了 %d 次，打开 %d 次", asked, opened)
	}
	asked = -100
	r.in = "\n"
	r.want(codeUser, []string{"等待超时"}, "call", "test/echo", "id=1")
	asked, opened, r.in = 2, 0, "n\n"
	if r.want(0, nil, "call", "test/echo", "id=1"); answer.Action != "decline" || opened != 0 {
		t.Error("取消后不该打开网页")
	}
}

func TestRefresh(t *testing.T) {
	f := newFake(t)
	r := f.signedIn(t, -time.Minute)
	var wg sync.WaitGroup
	for range 8 { // 8个进程同时续期，每个都要成功，续期令牌只能用一次
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "status")
			cmd.Env = append(os.Environ(), "MGW_TEST_MAIN=1", "MGW_HOME="+r.home, "MGW_URL=", "MGW_TOKEN=")
			if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "登录：有效") {
				t.Errorf("%v：%s", err, out)
			}
		})
	}
	wg.Wait()
	if n := f.refreshed.Load(); n != 1 {
		t.Errorf("续期了 %d 次", n)
	}
	if info, err := os.Stat(filepath.Join(r.home, "login.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("登录信息只能自己读：%v %v", info, err)
	}

	f.mu.Lock()
	f.access = "没到期就失效了"
	f.mu.Unlock()
	r.want(0, []string{"登录：有效"}, "status")
	if n := f.refreshed.Load(); n != 2 {
		t.Errorf("被拒绝后要续期一次，实际 %d 次", n)
	}
	f.mu.Lock()
	f.access, f.refresh = "全部作废", "全部作废"
	f.mu.Unlock()
	r.want(codeLogin, []string{"登录已失效", "mgw login " + f.URL}, "list")
	r.env = map[string]string{"MGW_URL": f.URL, "MGW_TOKEN": "全部作废"}
	r.want(0, []string{"使用 MGW_TOKEN"}, "status")
	r.env["MGW_TOKEN"] = "错的"
	r.want(codeLogin, []string{"MGW_TOKEN 无效"}, "status")
}

func TestExitCodes(t *testing.T) {
	f := newFake(t)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	site := httptest.NewServer(http.NotFoundHandler())
	defer site.Close()
	r := newRunner(t)
	r.want(codeUsage, []string{"用法：mgw"})
	r.want(codeUsage, []string{"没有 lst 命令"}, "lst")
	r.want(codeUsage, []string{"没有 --x 参数"}, "list", "--x")
	r.want(codeUsage, []string{"请填写 --json 的内容"}, "call", "a/b", "--json")
	r.want(codeUsage, []string{"多余的参数 b"}, "list", "a", "b")
	r.want(codeUsage, []string{"请填写网关地址"}, "login")
	r.want(codeUsage, []string{"需使用 https"}, "login", "http://mcp.example.com")
	r.want(codeLogin, []string{"mgw login <网关地址>"}, "status")
	r.want(0, []string{"未登录"}, "logout")
	r.want(codeGateway, []string{"连接被拒绝"}, "login", gone.URL)
	r.want(codeGateway, []string{"不是 MCP 网关"}, "login", site.URL)
	r.env = map[string]string{"MGW_TOKEN": "first"}
	r.want(codeLogin, []string{"未设置 MGW_URL"}, "list")
	r.env["MGW_URL"] = gone.URL
	r.want(codeGateway, []string{"连接被拒绝"}, "list")
	r.env["MGW_URL"] = site.URL
	r.want(codeGateway, []string{"不是 MCP 网关"}, "list")
	r.env["MGW_URL"] = f.URL
	saved := r.home
	r.home = ""
	r.want(0, []string{"test"}, "list")
	r.want(codeUsage, []string{"请设置 MGW_HOME"}, "login")
	r.home = saved
	for _, status := range []int32{500, 503} {
		f.status.Store(status)
		r.want(codeGateway, []string{"稍后重试"}, "list")
	}
	os.WriteFile(filepath.Join(r.home, "login.json"), []byte("{"), 0o600)
	r.env = nil
	r.want(codeLogin, []string{"无法读取登录信息"}, "list")

	for _, name := range slices.Sorted(maps.Keys(commands)) { // 帮助不能要求先登录
		r.want(0, []string{"用法：mgw " + name}, name, "-h")
	}
	out := r.want(0, []string{"--fields 字段"}, "call", "--help")
	for _, line := range strings.Split(usage+out+guide, "\n") {
		if strings.ContainsAny(line, "！您") {
			t.Errorf("文案不合规范：%s", line)
		}
	}
	cmd := exec.Command(os.Args[0], "list") // 真的以进程运行时，错误和退出码也要对
	cmd.Env = append(os.Environ(), "MGW_TEST_MAIN=1", "MGW_HOME="+t.TempDir(), "MGW_URL=", "MGW_TOKEN=")
	var problem bytes.Buffer
	cmd.Stderr = &problem
	out2, _ := cmd.Output()
	if cmd.ProcessState.ExitCode() != codeLogin || len(out2) > 0 || !strings.Contains(problem.String(), "未登录") {
		t.Errorf("%v %s %s", cmd.ProcessState, out2, problem.String())
	}
}

func TestGatewayURL(t *testing.T) {
	for in, want := range map[string]string{
		"mcp.example.com": "https://mcp.example.com", "https://MCP.example.com/all/mcp": "https://mcp.example.com",
		"localhost:8080": "http://localhost:8080", "127.0.0.1:1/x": "http://127.0.0.1:1", "http://[::1]:80": "http://[::1]:80",
		"http://mcp.example.com": "", "ftp://a": "", "": "", "http://localhost.evil.com": "",
	} {
		if got, err := gatewayURL(in); (err == nil) != (want != "") || err == nil && got != want {
			t.Errorf("%q：%q，%v", in, got, err)
		}
	}
}
