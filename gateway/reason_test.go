package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReason(t *testing.T) {
	for in, want := range map[string]string{
		`Get "http://no-such.invalid/a": dial tcp: lookup no-such.invalid: no such host`:                                                                    "域名 no-such.invalid 解析失败，请检查地址",
		`Get "http://a.b/": dial tcp: lookup a.b on 10.0.0.2:53: no such host`:                                                                              "域名 a.b 解析失败，请检查地址",
		`rpc error: code = Unavailable desc = connection error: desc = "transport: Error while dialing: dial tcp 127.0.0.1:1: connect: connection refused"`: "无法连接 127.0.0.1:1，请检查地址和服务状态",
		`Get "http://10.0.0.8/": dial tcp 10.0.0.8:80: i/o timeout`:                                                                                         "无法连接 10.0.0.8:80，请检查地址和网络",
		`Get "https://a/": tls: failed to verify certificate: x509: certificate signed by unknown authority`:                                                "上游服务的 TLS 证书不受信任，请检查证书",
		`tls: failed to verify certificate: x509: certificate has expired or is not yet valid: current time 2026-01-01`:                                     "上游服务的 TLS 证书已过期或未生效，请检查证书",
		`tls: failed to verify certificate: x509: certificate is valid for a.com, not b.com`:                                                                "上游服务的 TLS 证书与主机名不匹配，请检查地址",
		`x509: cannot validate certificate for 10.0.0.8 because it doesn't contain any IP SANs`:                                                             "上游服务的 TLS 证书与主机名不匹配，请检查地址",
		`x509: malformed certificate`:                                            "上游服务的 TLS 证书无效（malformed certificate）",
		`GET /slow：context deadline exceeded`:                                    timedOut,
		`/orders.Orders/Get 返回 DeadlineExceeded`:                                 timedOut,
		`Post "http://a/": EOF`:                                                  "连接中断，请检查服务状态",
		`unexpected EOF`:                                                         "连接中断，请检查服务状态",
		`JSON 格式错误：unexpected EOF`:                                               `JSON 格式错误：unexpected EOF`,
		`Get "ftp://x": unsupported protocol scheme "ftp"`:                       "地址需以 http:// 或 https:// 开头",
		`parse "127.0.0.1:80/a": first path segment in URL cannot contain colon`: "地址需以 http:// 或 https:// 开头",
		`parse "http://a b": invalid character " " in host name`:                 "地址格式错误，请检查地址",
		`rpc error: code = Unavailable desc = connection error: desc = "transport: Error while dialing: dial tcp: address http://a:1/: too many colons in address"`:        "地址格式需为 主机:端口",
		`rpc error: code = Unavailable desc = connection error: desc = "transport: authentication handshake failed: tls: first record does not look like a TLS handshake"`: "上游服务未启用 TLS，请关闭「启用 TLS」",
		`rpc error: code = Unavailable desc = connection error: desc = "error reading server preface: EOF"`:                                                                "无法建立 gRPC 连接，请检查地址和 TLS 设置",
		`rpc error: code = Internal desc = secret`:                                                        "上游服务返回 Internal",
		`calling "initialize": failed to decode response: invalid message version tag ""; expected "2.0"`: "该地址不是 MCP Server，请检查地址",
		`Get "http://a/": dial tcp 127.0.0.1:80: 第三方服务的地址指向内网（127.0.0.1），无法访问`:                            "第三方服务的地址指向内网（127.0.0.1），无法访问",
		`服务返回 500`:                         "服务返回 500",
		`凭证"a"未允许发送至 b:80`:                 `凭证"a"未允许发送至 b:80`,
		`something nobody has seen before`: `something nobody has seen before`,
	} {
		if got := Reason(errors.New(in)); got != want {
			t.Errorf("%s\n得到 %s\n应为 %s", in, got, want)
		}
	}
}

// TestReasonOnRealErrors 按文字认错误，标准库改了措辞就会失灵，所以要用真的错误重试一遍。
func TestReasonOnRealErrors(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	secure := httptest.NewTLSServer(http.NotFoundHandler())
	defer secure.Close()
	rude := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
	}))
	defer rude.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := l.Addr().String()
	l.Close()
	for url, want := range map[string]string{
		slow.URL:         timedOut,
		secure.URL:       "证书不受信任",
		rude.URL:         "连接中断",
		"http://" + free: "无法连接 " + free,
		strings.Replace(slow.URL, "p:", "ps:", 1): "不支持 HTTPS",
		"127.0.0.1:80/openapi.json":               "http://",
		"localhost:80/openapi.json":               "http://",
		"http://":                                 "地址格式错误",
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err == nil {
			_, err = http.DefaultClient.Do(req)
		}
		if err == nil || !strings.Contains(Reason(err), want) {
			t.Errorf("%s：%v → 应包含 %q", url, err, want)
		}
		cancel()
	}
}

func TestTimeoutIsExplained(t *testing.T) {
	e := start(t, nil, pub("read", nil), pub("write", func(p *Published) { p.Write = true }))
	e.fake.result = func(Call) (Result, error) { return Result{}, fmt.Errorf("GET /slow：%w", context.DeadlineExceeded) }
	if r := e.call(t, "alice", "read", `{"id":"1"}`); r.text() != "上游服务响应超时，请稍后重试。" || last(e).Detail != timedOut {
		t.Errorf("%s %+v", r.text(), last(e))
	}
	if r := e.call(t, "alice", "write", `{"id":"1"}`); !strings.HasPrefix(r.text(), "上游服务响应超时，操作可能已执行。") {
		t.Errorf("会改数据的，要提醒先查结果：%s", r.text())
	}
}

func TestCredentialFailureIsExplained(t *testing.T) {
	e := start(t, func(c *Config) {
		c.Credentials = func(context.Context, Caller, string, Tool) (Credential, error) {
			return Credential{}, errors.New(`Post "https://login.example.com/token": dial tcp 10.0.0.9:443: connect: connection refused`)
		}
	}, pub("read", nil))
	r := e.call(t, "alice", "read", `{"id":"1"}`)
	if want := "获取凭证失败：无法连接 10.0.0.9:443，请检查地址和服务状态"; last(e).Detail != want || strings.Contains(r.text(), "10.0.0.9") {
		t.Errorf("原因只写进记录，不告诉模型：%s %+v", r.text(), last(e))
	}
}

func TestRefusal(t *testing.T) {
	for _, c := range [][4]string{
		{"access_denied", "The user denied", "请求已被拒绝", "请求已被拒绝（access_denied：The user denied）"},
		{"invalid_client", "", "客户端 ID 或密钥错误，请联系管理员", "客户端 ID 或密钥错误（invalid_client）"},
		{"odd_code", "what", "odd_code：what", "odd_code：what"},
	} {
		if user, detail := Refusal(c[0], c[1]); user != c[2] || detail != c[3] {
			t.Errorf("%s：%q %q", c[0], user, detail)
		}
	}
}
