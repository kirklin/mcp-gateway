package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mcp-gateway/control"
	"mcp-gateway/internal/demo"
	"mcp-gateway/store/storetest"
)

// BenchmarkCall 量网关自己多花多少时间：同一个查询，直接问后端和经过网关各跑一遍，相减就是。
// 网关是完整的一套，核对令牌、访问策略、限流、隐藏敏感信息、记录都开着，只是和后端、数据库在同一台机器上。
//
//	go test -run '^$' -bench Call ./cmd/gateway
func BenchmarkCall(b *testing.B) {
	backend := httptest.NewServer(demo.New())
	b.Cleanup(backend.Close)
	n := launch(b, storetest.NewDSN(b), "", "all", nil)
	n.seeded(b, backend.URL)
	n.publish(b, "getOrder", func(s *control.ServerTool) { s.RatePerMin = 1_000_000_000 })
	until(b, "换上新版本", func() bool { return n.gateway.Version() == "2" })
	token := signIn(b, n.BaseURL, "admin", adminPassword).token()

	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 1000}}
	send := func(b *testing.B, req *http.Request, want string) {
		res, err := client.Do(req)
		if err != nil {
			b.Error(err)
			return
		}
		defer res.Body.Close()
		if body, _ := io.ReadAll(res.Body); res.StatusCode != 200 || !strings.Contains(string(body), want) {
			b.Errorf("%d %s", res.StatusCode, body)
		}
	}
	direct := func(b *testing.B) {
		req, _ := http.NewRequest("GET", backend.URL+"/orders/A1002", nil)
		send(b, req, `"A1002"`)
	}
	through := func(b *testing.B) {
		req, _ := http.NewRequest("POST", n.BaseURL+"/orders/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"getOrder","arguments":{"id":"A1002"},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`))
		req.Header = http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"}, "Authorization": {"Bearer " + token},
			"Mcp-Protocol-Version": {"2026-07-28"}, "Mcp-Method": {"tools/call"}, "Mcp-Name": {"getOrder"}}
		send(b, req, `"structuredContent":{"id":"A1002"`)
	}
	for _, c := range []struct {
		name string
		f    func(*testing.B)
	}{{"直接问后端", direct}, {"经过网关", through}} {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				c.f(b)
			}
		})
		b.Run(c.name+"，并发", func(b *testing.B) {
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					c.f(b)
				}
			})
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "次/秒")
		})
	}
}
