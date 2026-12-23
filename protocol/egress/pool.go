package egress

import (
	"cmp"
	"context"
	"crypto/tls"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Resolver 查一个主机名现在有哪些地址，格式为 ip:端口。返回空表示不用分配，按主机名直接连。
// 要接 Consul、Nacos 这类注册中心，实现它就行。
type Resolver interface {
	Resolve(ctx context.Context, host, port string) ([]string, error)
}

// DNS 用系统的域名解析。
type DNS struct{}

func (DNS) Resolve(ctx context.Context, host, port string) ([]string, error) {
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	return spread(ips, port), nil
}

// spread 挑出要分配的地址。同一台机器常常既有 IPv4 又有 IPv6，算两台就分不匀了，所以有 IPv4 时只用 IPv4。
// 只剩一台时没什么可分配，返回空。
func spread(ips []netip.Addr, port string) []string {
	var v4, v6 []string
	for _, ip := range ips {
		if ip = ip.Unmap(); ip.Is4() {
			v4 = append(v4, net.JoinHostPort(ip.String(), port))
		} else {
			v6 = append(v6, net.JoinHostPort(ip.String(), port))
		}
	}
	if len(v4) > 0 {
		v6 = v4
	}
	if len(v6) < 2 {
		return nil
	}
	return v6
}

const (
	maxFails = 3 // 连续出错几次就移出
	firstOut = 5 * time.Second
	longest  = 2 * time.Minute
)

// pool 是一个服务的全部地址。
type pool struct {
	host, port string
	find       Resolver
	every      time.Duration
	direct     *http.Transport
	each       func() *http.Transport // 按地址分开连接的那一份，用到时才建

	looking sync.Mutex // 同一时间只查一次

	mu      sync.Mutex
	all     []*address
	checked time.Time
}

// address 是其中一台，以及它最近的表现。
type address struct {
	addr  string
	busy  int       // 处理中的请求数
	fails int       // 连续出错的次数
	times int       // 连续被移出的次数
	until time.Time // 移出到什么时候
}

func newPool(n *Network, host, port string) *pool {
	return &pool{host: host, port: port, find: n.find, every: n.every, direct: n.direct, each: sync.OnceValue(func() *http.Transport {
		t := n.direct.Clone()
		t.Proxy = nil
		quick := *inside
		quick.Timeout = 2 * time.Second // 还有别的地址可用，不必在这一台上等太久
		t.DialContext = quick.DialContext
		if t.TLSClientConfig == nil {
			t.TLSClientConfig = &tls.Config{}
		}
		t.TLSClientConfig.ServerName = host // 连的是 IP，证书要按主机名来核对
		return t
	})}
}

type togetherKey struct{}

// Together 让用这个 ctx 发的请求都到同一台实例，除非那台连不上。
// 旧版 MCP Server 的会话只存在建立它的那台上，一次调用的几个请求不能分开。
func Together(ctx context.Context) context.Context {
	return context.WithValue(ctx, togetherKey{}, new(atomic.Pointer[address]))
}

// roundTrip 把请求发给其中一个地址。连不上就换一个：请求还没发出去，写操作也不会执行两遍。
// 请求发出去之后再失败，就不知道后端执行了没有，绝不能重发。
func (p *pool) roundTrip(req *http.Request) (*http.Response, error) {
	p.keepFresh()
	same, _ := req.Context().Value(togetherKey{}).(*atomic.Pointer[address])
	if same == nil {
		same = new(atomic.Pointer[address])
	}
	var tried []*address
	var last error
	for r := req; ; {
		a, balanced := p.pick(tried, same.Load())
		if !balanced {
			return p.direct.RoundTrip(r)
		}
		if a == nil {
			closeBody(r)
			return nil, last
		}
		res, refused, err := p.send(a, r)
		if err == nil {
			same.Store(a)
			res.Request = req
			return res, nil
		}
		if !refused || req.Body != nil && req.GetBody == nil {
			return nil, err
		}
		tried, last = append(tried, a), err
		p.refresh(time.Second)  // 连不上，多半是实例换了地址
		if req.GetBody != nil { // 上一次尝试已经把请求体关掉了
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			r = req.WithContext(req.Context())
			r.Body = body
		}
	}
}

// send 发给一个地址。refused 表示没连上，请求肯定没有发出去。
func (p *pool) send(a *address, req *http.Request) (res *http.Response, refused bool, err error) {
	var asked, got atomic.Bool
	ctx := httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		// 请求本身写错了的话，走不到这一步。标准库确定请求没发出去时会自己再来一遍，所以重新算
		GetConn: func(string) { asked.Store(true); got.Store(false) },
		GotConn: func(httptrace.GotConnInfo) { got.Store(true) },
	})
	r, u := req.WithContext(ctx), *req.URL
	u.Host = a.addr
	r.URL, r.Host = &u, cmp.Or(req.Host, req.URL.Host)
	res, err = p.each().RoundTrip(r)
	switch {
	case err == nil:
		how := fine
		if res.StatusCode >= 502 && res.StatusCode <= 504 {
			how = broken
		}
		var once sync.Once
		res.Body = &body{res.Body, req.Context(), how, func(o outcome) { once.Do(func() { p.done(a, o) }) }}
	case req.Context().Err() != nil || !asked.Load():
		p.done(a, unclear)
	case !got.Load():
		refused = true
		p.done(a, unreachable)
	default:
		p.done(a, broken)
	}
	return res, refused, err
}

// body 等响应读完了，才算这个请求处理完。
type body struct {
	io.ReadCloser
	ctx  context.Context
	how  outcome
	done func(outcome)
}

func (b *body) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf)
	switch {
	case err == nil:
	case err == io.EOF:
		b.done(b.how)
	case b.ctx.Err() != nil:
		b.done(unclear)
	default:
		b.done(broken)
	}
	return n, err
}

func (b *body) Close() error {
	b.done(b.how)
	return b.ReadCloser.Close()
}

type outcome int

const (
	fine        outcome = iota
	broken              // 连接中断，或者返回 502、503、504
	unreachable         // 连不上
	unclear             // 调用方取消或超时，说明不了什么
)

func (a *address) out() bool { return time.Now().Before(a.until) }

// pick 随机挑两个，选处理中请求少的那个。被移出的留到最后才用。都试过了就返回空。指定了 same 时先用它。
func (p *pool) pick(tried []*address, same *address) (a *address, balanced bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if same != nil && slices.Contains(p.all, same) && !slices.Contains(tried, same) {
		same.busy++
		return same, true
	}
	var good, bad []*address
	for _, a := range p.all {
		switch {
		case slices.Contains(tried, a):
		case a.out():
			bad = append(bad, a)
		default:
			good = append(good, a)
		}
	}
	if len(good) == 0 {
		good = bad
	}
	if len(good) == 0 {
		return nil, len(p.all) > 0
	}
	i := rand.IntN(len(good))
	a = good[i]
	if len(good) > 1 {
		if b := good[(i+1+rand.IntN(len(good)-1))%len(good)]; b.busy < a.busy {
			a = b
		}
	}
	a.busy++
	return a, true
}

// done 记下一个请求的结果，连续出错的地址暂时移出。
func (p *pool) done(a *address, how outcome) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a.busy--
	switch how {
	case fine:
		a.fails, a.times, a.until = 0, 0, time.Time{}
		return
	case unclear:
		return
	case unreachable: // 连都连不上，不用重试几次来确认
		a.fails = maxFails
	default:
		a.fails++
	}
	out := 0
	for _, b := range p.all {
		if b.out() {
			out++
		}
	}
	// 最多移出一半。大家都在出错时，问题多半不在某一台，全移出就一个请求也发不出去了。
	if a.fails < maxFails || a.out() || out >= len(p.all)/2 {
		return
	}
	a.until = time.Now().Add(min(firstOut<<min(a.times, 10), longest))
	a.times++
	a.fails = maxFails - 1 // 回来后再错一次就接着移出
}

// keepFresh 第一次用时等着查到地址；之后过一阵子在后台重查，不耽误手上的请求。
func (p *pool) keepFresh() {
	switch age := p.age(); {
	case age == never:
		p.refresh(p.every)
	case age >= p.every && p.looking.TryLock():
		go func() {
			defer p.looking.Unlock()
			p.lookup()
		}()
	}
}

const never time.Duration = 1<<63 - 1

func (p *pool) age() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.checked.IsZero() {
		return never
	}
	return time.Since(p.checked)
}

// refresh 重新查地址，刚查过就算了。
func (p *pool) refresh(older time.Duration) {
	p.looking.Lock()
	defer p.looking.Unlock()
	if p.age() >= older {
		p.lookup()
	}
}

func (p *pool) lookup() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	found, err := p.find.Resolve(ctx, p.host, p.port)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checked = time.Now()
	if err != nil {
		return // 域名解析偶尔会断，先用着上次的结果
	}
	old := map[string]*address{}
	for _, a := range p.all {
		old[a.addr] = a
	}
	p.all = nil
	slices.Sort(found)
	for _, addr := range slices.Compact(found) {
		p.all = append(p.all, cmp.Or(old[addr], &address{addr: addr}))
	}
}

func (p *pool) addrs() (all []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.all {
		all = append(all, a.addr)
	}
	return all
}

func (p *pool) count() Backend {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := Backend{Host: net.JoinHostPort(p.host, p.port)}
	for _, a := range p.all {
		if a.out() {
			b.Out++
		} else {
			b.OK++
		}
	}
	return b
}
