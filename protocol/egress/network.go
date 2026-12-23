package egress

import (
	"cmp"
	"context"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
)

// Network 是访问公司内部服务的网络。一个服务有多个地址时，由它分配请求；有服务网格时，全部交给网格。
type Network struct {
	find   Resolver
	every  time.Duration // 多久重新查一次地址
	direct *http.Transport

	mesh   *Mesh
	meshed *http.Transport
	joined func(*url.URL) (*url.URL, error) // 返回空表示不经过网格

	mu    sync.Mutex
	pools map[string]*pool
}

// Mesh 是服务网格的 Sidecar 代理。请求都发到 Addr，由它找到真正的服务。
type Mesh struct {
	Addr    string
	Headers map[string]string // 额外的请求头。值里的 {host} 换成服务的主机名
	Bypass  string            // 不经过 Sidecar 代理的服务，写法和 NO_PROXY 一样
}

// NewNetwork 的 mesh 为空时直接连接服务。
func NewNetwork(find Resolver, mesh *Mesh) *Network {
	n := &Network{find: find, mesh: mesh, every: 30 * time.Second, direct: transport(), pools: map[string]*pool{}}
	n.direct.DialContext = inside.DialContext
	if mesh != nil {
		n.meshed = transport()
		n.meshed.Proxy = nil
		n.meshed.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return toMesh.DialContext(ctx, "tcp", mesh.Addr)
		}
		n.joined = (&httpproxy.Config{HTTPProxy: "http://" + mesh.Addr, HTTPSProxy: "http://" + mesh.Addr, NoProxy: mesh.Bypass}).ProxyFunc()
	}
	return n
}

// toMesh 用来连 Sidecar 代理。它的地址由运维设置，常常就是链路本地地址，不用检查。
var toMesh = &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}

// Client 返回按这个网络收发的 HTTP 客户端。
func (n *Network) Client() *http.Client { return client(n) }

var ports = map[string]string{"http": "80", "https": "443"}

func (n *Network) RoundTrip(req *http.Request) (*http.Response, error) {
	ip, notIP := netip.ParseAddr(req.URL.Hostname())
	if notIP == nil && isMetadata(ip) { // 经过代理或网格时，拨号只看得到它们的地址，所以这里先查一遍
		closeBody(req)
		return nil, errMetadata
	}
	if n.meshes(req.URL) {
		r := req.WithContext(req.Context())
		r.Header = r.Header.Clone()
		for name, value := range n.mesh.headers(req.URL.Hostname()) {
			r.Header.Set(name, value)
		}
		return n.meshed.RoundTrip(r)
	}
	port := cmp.Or(req.URL.Port(), ports[req.URL.Scheme])
	if notIP == nil || port == "" {
		return n.direct.RoundTrip(req)
	}
	if proxy, err := n.direct.Proxy(req); proxy != nil || err != nil { // 发给哪台由代理决定
		return n.direct.RoundTrip(req)
	}
	return n.pool(req.URL.Scheme, req.URL.Hostname(), port).roundTrip(req)
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		req.Body.Close()
	}
}

func (n *Network) meshes(u *url.URL) bool {
	if n.mesh == nil {
		return false
	}
	via, err := n.joined(u)
	return via != nil && err == nil
}

func (m *Mesh) headers(host string) map[string]string {
	out := maps.Clone(m.Headers)
	for name, value := range out {
		out[name] = strings.ReplaceAll(value, "{host}", host)
	}
	return out
}

func (n *Network) pool(scheme, host, port string) *pool {
	n.mu.Lock()
	defer n.mu.Unlock()
	key := scheme + "://" + net.JoinHostPort(host, port)
	p := n.pools[key]
	if p == nil {
		p = newPool(n, host, port)
		n.pools[key] = p
	}
	return p
}

// Backend 是一个服务现在有几个地址可用、几个暂时移出。
type Backend struct {
	Host    string
	OK, Out int
}

// Backends 列出有多个地址的服务。
func (n *Network) Backends() []Backend {
	n.mu.Lock()
	pools := slices.Collect(maps.Values(n.pools))
	n.mu.Unlock()
	all := map[string]Backend{}
	for _, p := range pools {
		if b := p.count(); b.OK+b.Out > 0 {
			all[b.Host] = b
		}
	}
	return slices.SortedFunc(maps.Values(all), func(a, b Backend) int { return cmp.Compare(a.Host, b.Host) })
}
