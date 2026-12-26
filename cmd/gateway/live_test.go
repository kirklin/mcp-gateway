package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp-gateway/gateway"
	"mcp-gateway/protocol/egress"
)

// TestLive 用真实的第三方服务验证：不改对方一行代码，也不为它写适配代码，就能变成 MCP 工具。
// 需要联网，所以默认跳过。运行：LIVE=1 go test -run Live -v ./cmd/gateway
func TestLive(t *testing.T) {
	if os.Getenv("LIVE") == "" {
		t.Skip("设置 LIVE=1 才运行")
	}
	all := protocols(egress.NewNetwork(egress.DNS{}, nil))
	sources := map[string][]gateway.Source{
		"fx":      {{Protocol: "http-ext", URL: "https://api.frankfurter.dev/v1/openapi.json", Options: map[string]string{"baseURL": "https://api.frankfurter.dev/v1"}}},
		"weather": {{Protocol: "http-ext", URL: "https://api.weather.gov/openapi.json", Options: map[string]string{"baseURL": "https://api.weather.gov"}}},
		"pets":    {{Protocol: "http-ext", URL: "https://petstore3.swagger.io/api/v3/openapi.json", Options: map[string]string{"baseURL": "https://petstore3.swagger.io/api/v3"}}},
		"eliza":   {{Protocol: "grpc", URL: "demo.connectrpc.com:443", Options: map[string]string{"tls": "true"}}},
		"docs": { // 三家的 server 合成一个
			{Protocol: "mcp-ext", URL: "https://learn.microsoft.com/api/mcp"},
			{Protocol: "mcp-ext", URL: "https://docs.mcp.cloudflare.com/mcp"},
			{Protocol: "mcp-ext", URL: "https://mcp.deepwiki.com/mcp"},
		},
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	bySlug := map[string][]gateway.Published{}
	for slug, list := range sources {
		for _, src := range list {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				c, err := gateway.Import(ctx, all, src)
				if err != nil {
					t.Errorf("导入 %s：%v", src.URL, err)
				}
				mu.Lock()
				defer mu.Unlock()
				for _, tool := range c.Tools {
					bySlug[slug] = append(bySlug[slug], gateway.Published{Tool: tool, Select: src.Protocol != "mcp-ext"})
				}
			})
		}
	}
	wg.Wait()
	release := gateway.Release{Version: "live"}
	for slug, tools := range bySlug {
		release.Servers = append(release.Servers, gateway.Server{Slug: slug, Tools: tools})
	}
	cfg := localConfig("http://gateway.local", "t")
	cfg.Audit = func(e gateway.Event) {
		if e.Outcome == "failed" { // 原因不会告诉客户端，只在这里看得到
			t.Logf("%s/%s 失败：%s", e.Server, e.Tool, e.Detail)
		}
	}
	g, err := gateway.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Load(release); err != nil {
		t.Errorf("有工具编译失败：%v", err)
	}
	srv := httptest.NewServer(g.Handler())
	defer srv.Close()

	t.Run("calls", func(t *testing.T) {
		for name, c := range map[string]struct {
			slug, tool, args string
			check            func(t *testing.T, res *mcp.CallToolResult)
		}{
			"HTTP：汇率": {"fx", "get_date", `{"date":"2024-01-02","base":"USD","symbols":["EUR","JPY"]}`, sameJSON("https://api.frankfurter.dev/v1/2024-01-02?base=USD&symbols=EUR,JPY")},
			"HTTP：路径里带两个参数": {"fx", "get_start_date_end_date", `{"start_date":"2024-01-02","end_date":"2024-01-05","base":"USD","symbols":["EUR"]}`,
				sameJSON("https://api.frankfurter.dev/v1/2024-01-02..2024-01-05?base=USD&symbols=EUR")},
			"HTTP：气象站": {"weather", "obs_station", `{"stationId":"KSFO"}`, sameJSON("https://api.weather.gov/stations/KSFO")},
			"HTTP：裁剪返回": {"weather", "obs_station", `{"stationId":"KSFO","_fields":["properties.name"]}`, func(t *testing.T, res *mcp.CallToolResult) {
				if text(res) != `{"properties":{"name":"San Francisco, San Francisco International Airport"}}` {
					t.Error(text(res))
				}
			}},
			"HTTP：对方说查不到": {"weather", "obs_station", `{"stationId":"KZZZ9"}`, func(t *testing.T, res *mcp.CallToolResult) {
				if !res.IsError || !strings.Contains(text(res), `"status":404`) {
					t.Error(text(res))
				}
			}},
			"gRPC":           {"eliza", "ElizaService_Say", `{"sentence":"Hello, I feel happy today."}`, contains("sentence")},
			"MCP：微软":         {"docs", "microsoft_docs_search", `{"query":"Azure Functions timeout"}`, contains("learn.microsoft.com")},
			"MCP：Cloudflare": {"docs", "search_cloudflare_documentation", `{"query":"Durable Objects alarms"}`, contains("Durable Object")},
			"MCP：DeepWiki":   {"docs", "read_wiki_structure", `{"repoName":"modelcontextprotocol/go-sdk"}`, contains("1")},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
				defer cancel()
				cs := connect(t, ctx, srv.URL+"/"+c.slug+"/mcp")
				start := time.Now()
				res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: c.tool, Arguments: json.RawMessage(c.args)})
				if err != nil {
					t.Fatal(err)
				}
				c.check(t, res)
				t.Logf("%v %.150s", time.Since(start).Round(time.Millisecond), text(res))
			})
		}
		for slug := range sources {
			t.Run("列表："+slug, func(t *testing.T) {
				t.Parallel()
				list, err := connect(t, t.Context(), srv.URL+"/"+slug+"/mcp").ListTools(t.Context(), nil)
				if err != nil || len(list.Tools) != len(bySlug[slug]) {
					t.Fatalf("应有 %d 个工具：%v", len(bySlug[slug]), err)
				}
				raw, _ := json.Marshal(list.Tools)
				t.Logf("%d 个工具，定义共 %d KB", len(list.Tools), len(raw)>>10)
			})
		}
	})
}

type token struct{}

func (token) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer t")
	return http.DefaultTransport.RoundTrip(r)
}

func connect(t *testing.T, ctx context.Context, url string) *mcp.ClientSession {
	t.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "live", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: token{}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func text(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if c, ok := c.(*mcp.TextContent); ok {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

func contains(want string) func(*testing.T, *mcp.CallToolResult) {
	return func(t *testing.T, res *mcp.CallToolResult) {
		if res.IsError || !strings.Contains(text(res), want) {
			t.Errorf("应包含 %q：%.300s", want, text(res))
		}
	}
}

// sameJSON 绕开网关直接访问原接口，对比两边的结果。
func sameJSON(url string) func(*testing.T, *mcp.CallToolResult) {
	return func(t *testing.T, res *mcp.CallToolResult) {
		req, _ := http.NewRequest("GET", url, nil)
		req.Header = http.Header{"User-Agent": {gateway.ClientName}, "Accept": {"application/json"}}
		direct, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer direct.Body.Close()
		raw, _ := io.ReadAll(direct.Body)
		var want, got any
		if json.Unmarshal(raw, &want) != nil || json.Unmarshal([]byte(text(res)), &got) != nil || !reflect.DeepEqual(want, got) {
			t.Errorf("和直接访问的结果不同\n网关：%.300s\n直接：%.300s", text(res), raw)
		}
	}
}

// localConfig 是测试用的接线：一个固定令牌，什么工具都能用，不带凭证。
func localConfig(baseURL, token string) gateway.Config {
	return gateway.Config{
		BaseURL: baseURL, AuthServers: []string{baseURL}, Secret: make([]byte, 32), Protocols: protocols(egress.NewNetwork(egress.DNS{}, nil)),
		Verify: func(_ context.Context, got, _ string) (gateway.Caller, time.Time, error) {
			if got != token {
				return gateway.Caller{}, time.Time{}, errors.New("令牌不对")
			}
			return gateway.Caller{User: "local", Agent: "local"}, time.Now().Add(time.Hour), nil
		},
		Allow: func(gateway.Caller) func(string, gateway.Published) bool {
			return func(string, gateway.Published) bool { return true }
		},
		Credentials: func(context.Context, gateway.Caller, string, gateway.Tool) (gateway.Credential, error) {
			return gateway.Credential{}, nil
		},
	}
}
