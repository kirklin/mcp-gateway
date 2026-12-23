// Package mcpproxy 代理已有的 MCP server，包括第三方的。
package mcpproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp-gateway/gateway"
	"mcp-gateway/protocol/egress"
)

const (
	statelessVersion = "2026-07-28"
	maxResponse      = 10 << 20
)

type proxy struct {
	http *http.Client

	mu       sync.Mutex
	sessions map[string]*mcp.ClientSession // 只放无状态的 server，一个地址一个
}

func New(client *http.Client) gateway.Protocol {
	c := *client
	c.Transport = transport{client.Transport}
	return &proxy{http: &c, sessions: map[string]*mcp.ClientSession{}}
}

type binding struct {
	URL  string `json:"url"`
	Name string `json:"name"` // 上游的工具名。对外的名字可以不一样
}

func (p *proxy) Import(ctx context.Context, src gateway.Source) (gateway.Catalog, error) {
	u, err := url.Parse(src.URL)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
		return gateway.Catalog{}, fmt.Errorf("地址%q无效，正确的格式为 https://example.com/mcp", src.URL)
	}
	ctx, out := attach(ctx, src.Credential)
	cs, err := p.connect(ctx, src.URL)
	if err != nil {
		return gateway.Catalog{}, out.explain(err)
	}
	defer cs.Close()
	var c gateway.Catalog
	name := gateway.Namer()
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return c, out.explain(err)
		}
		schema, err := json.Marshal(t.InputSchema)
		if err != nil {
			return c, err
		}
		b, err := json.Marshal(binding{URL: src.URL, Name: t.Name})
		if err != nil {
			return c, err
		}
		c.Tools = append(c.Tools, gateway.Tool{
			Name: name(t.Name), Description: t.Description, InputSchema: schema, Binding: b, Key: t.Name, Host: u.Host,
			Write: t.Annotations == nil || !t.Annotations.ReadOnlyHint, // 上游自己说的，只能当参考，审核时要看
		})
	}
	return c, nil
}

func (p *proxy) Compile(t gateway.Tool) (gateway.CallFunc, error) {
	var b binding
	if err := json.Unmarshal(t.Binding, &b); err != nil {
		return nil, err
	}
	if u, err := url.Parse(b.URL); err != nil || t.Host != "" && t.Host != u.Host { // 凭证按 Host 放行，两者必须是同一台
		return nil, fmt.Errorf("服务地址 %s 与工具的目标主机 %s 不一致", b.URL, t.Host)
	}
	return func(ctx context.Context, c gateway.Call) (gateway.Result, error) {
		ctx, out := attach(ctx, gateway.Credential{Header: c.Header, Query: c.Query})
		cs, done, err := p.session(ctx, b.URL)
		if err != nil {
			return gateway.Result{}, out.explain(err)
		}
		defer done()

		meta := mcp.Meta{mcp.MetaKeyClientCapabilities: relayed(c.Capabilities)}
		if tp := c.Header.Get("Traceparent"); tp != "" {
			meta["traceparent"] = tp
		}
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Meta: meta, Name: b.Name, Arguments: c.Args,
			InputResponses: c.InputResponses, RequestState: c.RequestState,
		})
		if err != nil {
			if ctx.Err() == nil { // 客户端取消或超时，不是连接的问题
				p.forget(b.URL, cs)
			}
			return refused(out.explain(err))
		}
		delete(res.Meta, mcp.MetaKeyServerInfo) // 对客户端来说，server 是网关
		return gateway.Result{MCP: res}, nil
	}, nil
}

// refused 处理上游用协议错误给出的回答。
func refused(err error) (gateway.Result, error) {
	var wire *jsonrpc.Error
	switch {
	case !errors.As(err, &wire), wire.Code == mcp.CodeMissingRequiredClientCapabilities: // 后一种由核心转告客户端
		return gateway.Result{}, err
	case wire.Code == jsonrpc.CodeInvalidParams: // 老 server 常用它报参数错误，模型看了可以改
		b, err := json.Marshal(map[string]string{"error": wire.Message})
		return gateway.Result{JSON: b, IsError: true}, err
	default: // 错误说明是上游写的，可能有敏感数据，不进日志
		return gateway.Result{}, fmt.Errorf("上游服务返回错误 %d", wire.Code)
	}
}

// relayed 是转告给上游的客户端能力。只转 elicitation，也就是向用户提问。
// sampling 和 roots 会让第三方用上客户端的模型和文件目录，不放行。
func relayed(c *mcp.ClientCapabilities) map[string]any {
	out := map[string]any{}
	if c != nil && c.Elicitation != nil {
		out["elicitation"] = c.Elicitation
	}
	return out
}

// session 返回到上游的连接。
//
// 2026-07-28 起的 server 没有会话，所有用户共用一个连接对象，凭证随每次请求单独带。
// 更早的 server 有会话，而会话属于某一个用户，所以每次调用单独建，用完就关。
func (p *proxy) session(ctx context.Context, url string) (cs *mcp.ClientSession, done func(), err error) {
	p.mu.Lock()
	cs = p.sessions[url]
	p.mu.Unlock()
	if cs != nil {
		return cs, func() {}, nil
	}
	if cs, err = p.connect(ctx, url); err != nil {
		return nil, nil, err
	}
	if cs.InitializeResult().ProtocolVersion < statelessVersion {
		return cs, func() { go cs.Close() }, nil // 关会话要再发一个请求，不让用户等
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if other := p.sessions[url]; other != nil { // 别的请求抢先建好了
		go cs.Close()
		return other, func() {}, nil
	}
	p.sessions[url] = cs
	return cs, func() {}, nil
}

// forget 在出错后丢掉连接，下次重新协商。上游升级或回滚协议版本时，靠它自动恢复。
func (p *proxy) forget(url string, cs *mcp.ClientSession) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sessions[url] == cs {
		delete(p.sessions, url)
		go cs.Close() // 会等正在进行的调用结束
	}
}

func (p *proxy) connect(ctx context.Context, url string) (*mcp.ClientSession, error) {
	c := mcp.NewClient(&mcp.Implementation{Name: gateway.ClientName, Version: "1"}, &mcp.ClientOptions{
		Capabilities:   &mcp.ClientCapabilities{},                  // 网关自己不替用户回答任何问题
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}, // 上游的提问原样转给客户端
	})
	return c.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: url, HTTPClient: p.http, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
}

// outgoing 跟着一次调用走：带着它的凭证，并记下上游是不是不认。
type outgoing struct {
	gateway.Credential
	unauthorized atomic.Bool
}

type outgoingKey struct{}

func attach(ctx context.Context, c gateway.Credential) (context.Context, *outgoing) {
	out := &outgoing{Credential: c}
	return egress.Together(context.WithValue(ctx, outgoingKey{}, out)), out
}

// explain 在上游回过 401 时，把 SDK 的错误换成核心认得的那个。
func (o *outgoing) explain(err error) error {
	if o.unauthorized.Load() {
		return fmt.Errorf("上游服务返回401：%w", gateway.ErrUnauthorized)
	}
	if u := (*url.Error)(nil); errors.As(err, &u) && len(o.Query) > 0 {
		return u.Err // 去掉完整的网址，里面有密钥
	}
	return err
}

// transport 给每个请求带上这次调用的凭证，并限制返回的大小。
type transport struct{ next http.RoundTripper }

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	out, _ := r.Context().Value(outgoingKey{}).(*outgoing)
	if out != nil {
		for k, v := range out.Header {
			r.Header[http.CanonicalHeaderKey(k)] = v
		}
		if len(out.Query) > 0 {
			q := r.URL.Query()
			maps.Copy(q, out.Query)
			r.URL.RawQuery = q.Encode()
		}
	}
	res, err := t.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if out != nil && res.StatusCode == http.StatusUnauthorized {
		out.unauthorized.Store(true)
	}
	res.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(res.Body, maxResponse), res.Body}
	return res, nil
}
