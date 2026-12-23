package mcpproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp-gateway/gateway"
	"mcp-gateway/protocol/egress"
)

const schema = `{"type":"object","properties":{"region":{"type":"string","x-mcp-header":"Region"}}}`

// upstream 启动一个上游 MCP server。old 表示只支持有会话的旧版协议。
func upstream(t *testing.T, old bool) (url string, requests *atomic.Int64) {
	s := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1"}, &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{}})
	if old {
		s = mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1"}, &mcp.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	}
	// whoami 说出它看到的身份和镜像请求头。
	s.AddTool(&mcp.Tool{Name: "who.am.i", InputSchema: json.RawMessage(schema), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			tp, _ := r.Params.Meta["traceparent"].(string)
			return &mcp.CallToolResult{StructuredContent: map[string]any{
				"auth": r.Extra.Header.Get("Authorization"), "region": r.Extra.Header.Get("Mcp-Param-Region"), "trace": tp, "big": json.Number("9007199254740993"),
			}, Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
	// ask 先向用户提一个问题，再继续。
	s.AddTool(&mcp.Tool{Name: "ask", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if a, _ := r.Params.InputResponses["q"].(*mcp.ElicitResult); a != nil {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: a.Action + " " + r.Params.RequestState}}}, nil
			}
			caps := r.ClientCapabilities()
			if caps == nil || caps.Elicitation == nil {
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "客户端不能提问"}}}, nil
			}
			return &mcp.CallToolResult{RequestState: "step-1", InputRequests: mcp.InputRequestMap{"q": &mcp.ElicitParams{Mode: "form", Message: "继续吗", RequestedSchema: json.RawMessage(`{"type":"object","properties":{}}`)}}}, nil
		})
	// fail 用协议错误回答，错误码由参数指定。
	s.AddTool(&mcp.Tool{Name: "fail", InputSchema: json.RawMessage(`{"type":"object","properties":{"code":{"type":"integer"}}}`)},
		func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var a struct{ Code int64 }
			json.Unmarshal(r.Params.Arguments, &a)
			return nil, &jsonrpc.Error{Code: a.Code, Message: "手机号 13800000000 不对"}
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: !old})
	requests = new(atomic.Int64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	return srv.URL, requests
}

func load(t *testing.T, old bool) (map[string]gateway.CallFunc, *atomic.Int64, *proxy) {
	url, n := upstream(t, old)
	p := New(&http.Client{Transport: http.DefaultTransport})
	c, err := p.Import(t.Context(), gateway.Source{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]gateway.CallFunc{}
	for _, tool := range c.Tools {
		if (tool.Name != "who_am_i") != tool.Write {
			t.Errorf("%s 的读写标记不对", tool.Name)
		}
		if out[tool.Name], err = p.Compile(tool); err != nil {
			t.Fatal(err)
		}
	}
	if out["who_am_i"] == nil || out["ask"] == nil {
		t.Fatalf("工具不对：%+v", c.Tools)
	}
	n.Store(0)
	return out, n, p.(*proxy)
}

// TestCredentials 凭证可以放在网址里；上游不认时要能认出来，错误里不能带出密钥。
func TestCredentials(t *testing.T) {
	for name, old := range map[string]bool{"2026-07-28": false, "2025-11-25": true} {
		t.Run(name, func(t *testing.T) {
			target, _ := upstream(t, old)
			real, _ := url.Parse(target)
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("key") != "good" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				httputil.NewSingleHostReverseProxy(real).ServeHTTP(w, r)
			}))
			t.Cleanup(front.Close)
			p := New(&http.Client{Transport: http.DefaultTransport})
			cred := func(k string) gateway.Credential { return gateway.Credential{Query: url.Values{"key": {k}}} }
			if _, err := p.Import(t.Context(), gateway.Source{URL: front.URL, Credential: cred("bad")}); !errors.Is(err, gateway.ErrUnauthorized) {
				t.Errorf("导入时要认出 401：%v", err)
			}
			c, err := p.Import(t.Context(), gateway.Source{URL: front.URL, Credential: cred("good")})
			if err != nil || c.Tools[len(c.Tools)-1].Key != "who.am.i" || c.Tools[0].Host != strings.TrimPrefix(front.URL, "http://") {
				t.Fatalf("%+v %v", c, err)
			}
			f, err := p.Compile(c.Tools[len(c.Tools)-1])
			if err != nil {
				t.Fatal(err)
			}
			call := func(k string) error {
				_, err := f(t.Context(), gateway.Call{Args: json.RawMessage(`{}`), Query: cred(k).Query})
				return err
			}
			if err := call("good"); err != nil {
				t.Error(err)
			}
			if err := call("SECRET"); !errors.Is(err, gateway.ErrUnauthorized) || strings.Contains(err.Error(), "SECRET") {
				t.Errorf("调用时要认出 401，且不带出密钥：%v", err)
			}
			if err := call("good"); err != nil {
				t.Errorf("一个人的凭证不对，不能影响后面的调用：%v", err)
			}
			front.Close()
			if err := call("SECRET"); err == nil || strings.Contains(err.Error(), "SECRET") {
				t.Errorf("连不上时，错误里也不能有密钥：%v", err)
			}
			wrong := c.Tools[0]
			wrong.Host = "other.example.com"
			if _, err := p.Compile(wrong); err == nil {
				t.Error("注册的主机和真正要去的不一致，应该编译失败")
			}
		})
	}
	if _, err := New(http.DefaultClient).Import(t.Context(), gateway.Source{URL: "ftp://x"}); err == nil {
		t.Error("地址不对应该报错")
	}
}

type who struct {
	Auth, Region, Trace string
	Big                 json.Number
}

func whoami(t *testing.T, f gateway.CallFunc, user string) who {
	t.Helper()
	res, err := f(t.Context(), gateway.Call{Args: json.RawMessage(`{"region":"eu"}`), Header: http.Header{
		"Authorization": {"Bearer " + user}, "Traceparent": {"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}}})
	if err != nil {
		t.Error(err)
		return who{}
	}
	raw, _ := json.Marshal(res.MCP.StructuredContent)
	var w who
	json.Unmarshal(raw, &w)
	if _, ok := res.MCP.Meta[mcp.MetaKeyServerInfo]; ok {
		t.Error("上游的 serverInfo 应该去掉")
	}
	return w
}

func TestProxy(t *testing.T) {
	for name, old := range map[string]bool{"2026-07-28": false, "2025-11-25": true} {
		t.Run(name, func(t *testing.T) {
			tools, n, p := load(t, old)
			var wg sync.WaitGroup
			for i := range 20 {
				user := string(rune('a' + i))
				wg.Go(func() {
					w := whoami(t, tools["who_am_i"], user)
					if w.Auth != "Bearer "+user || w.Big != "9007199254740993" {
						t.Errorf("用户 %s 的调用串了身份，或大整数变了：%+v", user, w)
					}
					if !old && (w.Region != "eu" || !strings.HasPrefix(w.Trace, "00-0af7")) {
						t.Errorf("镜像请求头或链路追踪没有带到：%+v", w)
					}
				})
			}
			wg.Wait()
			if shared := len(p.sessions); shared != map[bool]int{false: 1, true: 0}[old] {
				t.Errorf("共用的连接有 %d 个", shared)
			}
			n.Store(0)
			whoami(t, tools["who_am_i"], "z")
			if !old && n.Load() != 1 {
				t.Errorf("新版上游一次调用应该只发一个请求，实际 %d 个", n.Load())
			}
		})
	}
}

func TestUpstreamQuestion(t *testing.T) {
	tools, _, _ := load(t, false)
	caps := &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}}
	res, err := tools["ask"](t.Context(), gateway.Call{Args: json.RawMessage(`{}`), Capabilities: caps})
	if err != nil || !res.MCP.NeedsInput() || res.MCP.RequestState != "step-1" {
		t.Fatalf("上游的提问应该原样转出来：%+v %v", res.MCP, err)
	}
	res, err = tools["ask"](t.Context(), gateway.Call{Args: json.RawMessage(`{}`), Capabilities: caps, RequestState: "step-1",
		InputResponses: mcp.InputResponseMap{"q": &mcp.ElicitResult{Action: "accept"}}})
	if err != nil || res.MCP.Content[0].(*mcp.TextContent).Text != "accept step-1" {
		t.Errorf("用户的回答应该转给上游：%+v %v", res.MCP, err)
	}
	res, err = tools["ask"](t.Context(), gateway.Call{Args: json.RawMessage(`{}`)})
	if err != nil || !res.MCP.IsError {
		t.Errorf("客户端不能提问时，上游应该知道：%+v %v", res.MCP, err)
	}
}

func TestCancelledCallKeepsSharedSession(t *testing.T) {
	tools, _, p := load(t, false)
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := tools["who_am_i"](ctx, gateway.Call{Args: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	cancel() // 建立连接的那个请求结束了，别人还要接着用
	if _, err := tools["who_am_i"](ctx, gateway.Call{Args: json.RawMessage(`{}`)}); err == nil {
		t.Error("已取消的调用应该报错")
	}
	if w := whoami(t, tools["who_am_i"], "b"); w.Auth != "Bearer b" || len(p.sessions) != 1 {
		t.Errorf("共用的连接受了影响：%+v", w)
	}
}

// TestUpstreamErrors 参数错误要让模型看到，好改了重试；别的错误算故障，而且不能把上游写的文字带进日志。
func TestUpstreamErrors(t *testing.T) {
	for name, old := range map[string]bool{"2026-07-28": false, "2025-11-25": true} {
		t.Run(name, func(t *testing.T) {
			tools, _, _ := load(t, old)
			fail := func(code string) (gateway.Result, error) {
				return tools["fail"](t.Context(), gateway.Call{Args: json.RawMessage(`{"code":` + code + `}`)})
			}
			res, err := fail("-32602")
			if err != nil || !res.IsError || !strings.Contains(string(res.JSON), "13800000000") {
				t.Errorf("参数错误应该转给模型：%s %v", res.JSON, err)
			}
			_, err = fail("-32603")
			if err == nil || strings.Contains(err.Error(), "138") || !strings.Contains(err.Error(), "-32603") {
				t.Errorf("故障里应该只有错误码：%v", err)
			}
		})
	}
}

// instances 是假的地址簿，把一个主机名指到几台实例。
type instances []string

func (i instances) Resolve(context.Context, string, string) ([]string, error) { return i, nil }

// TestManyInstances 服务有几台实例、其中一台连不上时也要能用。旧版服务的会话只在其中一台上，一次调用不能分到两台。
func TestManyInstances(t *testing.T) {
	for name, old := range map[string]bool{"2026-07-28": false, "2025-11-25": true} {
		t.Run(name, func(t *testing.T) {
			gone := httptest.NewServer(nil)
			gone.Close()
			all, hits := instances{gone.Listener.Addr().String()}, []*atomic.Int64{}
			for range 2 {
				target, n := upstream(t, old)
				all, hits = append(all, strings.TrimPrefix(target, "http://")), append(hits, n)
			}
			p := New(egress.NewNetwork(all, nil).Client())
			c, err := p.Import(t.Context(), gateway.Source{URL: "http://localhost:1/mcp"})
			if err != nil {
				t.Fatal(err)
			}
			call, err := p.Compile(c.Tools[slices.IndexFunc(c.Tools, func(t gateway.Tool) bool { return t.Name == "who_am_i" })])
			if err != nil {
				t.Fatal(err)
			}
			for range 30 {
				if res, err := call(t.Context(), gateway.Call{Args: json.RawMessage(`{}`)}); err != nil || res.IsError {
					t.Fatal(string(res.JSON), err)
				}
			}
			if hits[0].Load() == 0 || hits[1].Load() == 0 {
				t.Errorf("两台都要分到请求：%d %d", hits[0].Load(), hits[1].Load())
			}
		})
	}
}
