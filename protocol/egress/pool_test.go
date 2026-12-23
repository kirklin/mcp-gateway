package egress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestMain 去掉开发机上的代理设置，不然假的主机名会被发给代理。
func TestMain(m *testing.M) {
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		os.Unsetenv(name)
	}
	m.Run()
}

// book 是假的地址簿，把主机名指到本机的几个端口。
type book struct {
	mu    sync.Mutex
	addrs map[string][]string
	asked int
}

func (b *book) Resolve(_ context.Context, host, _ string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked++
	addrs, ok := b.addrs[host]
	if !ok {
		return nil, errors.New("查不到")
	}
	return slices.Clone(addrs), nil
}

func (b *book) set(host string, addrs ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.addrs[host] = addrs; addrs == nil {
		delete(b.addrs, host)
	}
}

func network(host string, addrs ...string) (*Network, *book) {
	b := &book{addrs: map[string][]string{host: addrs}}
	return NewNetwork(b, nil), b
}

// instance 是服务的一台实例，记着收到了几个请求。
type instance struct {
	*httptest.Server
	addr string
	hits atomic.Int32
}

func serve(t *testing.T, h http.HandlerFunc) *instance {
	i := &instance{}
	i.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i.hits.Add(1)
		if h != nil {
			h(w, r)
		}
	}))
	i.addr = i.Listener.Addr().String()
	t.Cleanup(i.Close)
	return i
}

// dead 返回一个没人监听的地址。
func dead(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func post(c *http.Client, url, body string) (int, string, error) {
	res, err := c.Post(url, "text/plain", strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return res.StatusCode, string(b), err
}

func TestSpread(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.0.1 10.0.0.2":         "10.0.0.1:80 10.0.0.2:80",
		"10.0.0.1 10.0.0.2 fd00::1": "10.0.0.1:80 10.0.0.2:80",
		"127.0.0.1 ::1":             "",
		"10.0.0.1":                  "",
		"fd00::1 fd00::2":           "[fd00::1]:80 [fd00::2]:80",
		"::ffff:10.0.0.1 10.0.0.2":  "10.0.0.1:80 10.0.0.2:80",
	} {
		var ips []netip.Addr
		for _, s := range strings.Fields(in) {
			ips = append(ips, netip.MustParseAddr(s))
		}
		if got := strings.Join(spread(ips, "80"), " "); got != want {
			t.Errorf("%s：得到 %q", in, got)
		}
	}
}

func TestBalances(t *testing.T) {
	var all []*instance
	var addrs []string
	for range 3 {
		i := serve(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.Host) })
		all, addrs = append(all, i), append(addrs, i.addr)
	}
	n, _ := network("orders", addrs...)
	for range 300 {
		if _, host, err := post(n.Client(), "http://orders:8080/x", "1"); err != nil || host != "orders:8080" {
			t.Fatalf("Host 要保持原来的主机名：%q %v", host, err)
		}
	}
	for _, i := range all {
		if hits := i.hits.Load(); hits < 60 || hits > 140 {
			t.Errorf("%s 收到 %d 个请求，应该接近 100", i.addr, hits)
		}
	}
	if b := n.Backends(); len(b) != 1 || b[0] != (Backend{"orders:8080", 3, 0}) {
		t.Errorf("%+v", b)
	}
}

// TestAvoidsBusy 有一台卡住时，新的请求要发给空闲的那台。
func TestAvoidsBusy(t *testing.T) {
	release, stuck := make(chan struct{}), make(chan struct{}, 1)
	slow := serve(t, func(http.ResponseWriter, *http.Request) { stuck <- struct{}{}; <-release })
	quick := serve(t, nil)
	n, b := network("orders", slow.addr)
	var held sync.WaitGroup
	held.Go(func() { post(n.Client(), "http://orders/x", "1") })
	<-stuck
	b.set("orders", slow.addr, quick.addr)
	n.pool("http", "orders", "80").refresh(0)
	for range 20 {
		if _, _, err := post(n.Client(), "http://orders/x", "1"); err != nil {
			t.Error(err)
		}
	}
	close(release)
	held.Wait()
	if slow.hits.Load() != 1 || quick.hits.Load() != 20 {
		t.Errorf("卡住的收到 %d 个，空闲的收到 %d 个", slow.hits.Load(), quick.hits.Load())
	}
}

// TestRefusedTriesNext 连不上时换一个地址，写操作也要成功，而且只执行一次。
func TestRefusedTriesNext(t *testing.T) {
	alive := serve(t, func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) })
	n, _ := network("orders", dead(t), alive.addr)
	for range 20 {
		if code, body, err := post(n.Client(), "http://orders/x", "退款"); err != nil || code != 200 || body != "退款" {
			t.Fatalf("%d %q %v", code, body, err)
		}
	}
	if hits := alive.hits.Load(); hits != 20 {
		t.Errorf("发了 20 个请求，执行了 %d 次", hits)
	}
	if b := n.Backends()[0]; b.OK != 1 || b.Out != 1 {
		t.Errorf("连不上的要移出：%+v", b)
	}

	n, _ = network("orders", dead(t), dead(t))
	if _, _, err := post(n.Client(), "http://orders/x", "1"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("都连不上时要说明原因：%v", err)
	}
}

// TestSentIsNeverRepeated 请求发出去之后断线，不知道有没有执行，不能再发一遍。
func TestSentIsNeverRepeated(t *testing.T) {
	cut := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
	}
	one, two := serve(t, cut), serve(t, cut)
	n, _ := network("orders", one.addr, two.addr)
	for i := range int32(8) {
		if _, _, err := post(n.Client(), "http://orders/x", "退款"); err == nil {
			t.Fatal("应该报错")
		}
		if total := one.hits.Load() + two.hits.Load(); total != i+1 {
			t.Fatalf("发了 %d 个请求，后端收到 %d 个", i+1, total)
		}
	}
	if b := n.Backends()[0]; b.OK != 1 || b.Out != 1 {
		t.Errorf("最多移出一半：%+v", b)
	}
}

// TestBadRequestBlamesNobody 请求本身写错了，不能算到后端头上。
func TestBadRequestBlamesNobody(t *testing.T) {
	alive := serve(t, nil)
	n, _ := network("orders", alive.addr, dead(t))
	for range 5 {
		req, _ := http.NewRequest("GET", "http://orders/x", nil)
		req.Header.Set("X-Id", "a\nb")
		if _, err := n.Client().Do(req); err == nil {
			t.Fatal("应该报错")
		}
	}
	if b := n.Backends()[0]; b.Out != 0 {
		t.Errorf("%+v", b)
	}
}

// TestOut 用假的时钟检查移出和恢复。
func TestOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, _ := network("orders", "a:1", "b:1", "c:1", "d:1")
		p := n.pool("http", "orders", "80")
		p.refresh(0)
		a := p.all[0]
		report := func(a *address, how ...outcome) {
			for _, o := range how {
				a.busy++
				p.done(a, o)
			}
		}
		report(a, broken, broken, unclear, fine, broken, broken)
		if a.out() {
			t.Error("没有连续出错3次，不该移出")
		}
		report(a, broken)
		for _, want := range []time.Duration{5, 10, 20, 40, 80, 120, 120} {
			want *= time.Second
			if !a.out() || time.Until(a.until) != want {
				t.Fatalf("应该移出 %v，还剩 %v", want, time.Until(a.until))
			}
			report(a, broken) // 移出之前发出去的请求失败了，不能延长
			time.Sleep(want)
			if a.out() {
				t.Fatal("到时间要放回来")
			}
			report(a, broken) // 回来后再错一次就接着移出
		}
		time.Sleep(longest)
		report(a, fine)
		report(a, broken, broken)
		if a.out() {
			t.Error("成功过一次，就要重新开始算")
		}
		for _, x := range p.all {
			report(x, unreachable)
		}
		if b := p.count(); b.OK != 2 || b.Out != 2 {
			t.Errorf("全部连不上时，最多移出一半：%+v", b)
		}
		seen := map[string]bool{}
		var tried []*address
		for x, _ := p.pick(tried, nil); x != nil; x, _ = p.pick(tried, nil) {
			if tried = append(tried, x); len(tried) > 2 != x.out() {
				t.Error("移出的要留到最后才用")
			}
			seen[x.addr] = true
		}
		if len(seen) != 4 {
			t.Errorf("都要试到：%v", seen)
		}
	})
}

// TestStatusCounts 后端返回 503 也算出错，但回答要原样交回去。
func TestStatusCounts(t *testing.T) {
	bad := serve(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "忙", 503) })
	good := serve(t, nil)
	n, _ := network("orders", bad.addr, good.addr)
	for range 60 {
		if code, _, err := post(n.Client(), "http://orders/x", "1"); err != nil || code != 200 && code != 503 {
			t.Fatal(code, err)
		}
	}
	if hits := bad.hits.Load(); hits != maxFails {
		t.Errorf("连续出错 %d 次就该移出，却收到 %d 个请求", maxFails, hits)
	}
}

func TestHTTPS(t *testing.T) {
	var addrs []string
	roots := x509.NewCertPool()
	var conns atomic.Int32
	for range 2 {
		s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, r.TLS.ServerName+" "+r.Host+" "+r.Proto)
		}))
		s.EnableHTTP2 = true
		s.Config.ConnState = func(_ net.Conn, st http.ConnState) {
			if st == http.StateNew {
				conns.Add(1)
			}
		}
		s.Config.ErrorLog = quiet
		s.StartTLS()
		t.Cleanup(s.Close)
		roots.AddCert(s.Certificate())
		addrs = append(addrs, s.Listener.Addr().String())
	}
	n, b := network("example.com", addrs...)
	n.direct.TLSClientConfig = &tls.Config{RootCAs: roots}
	for range 20 {
		if _, got, err := post(n.Client(), "https://example.com:8443/x", "1"); err != nil || got != "example.com example.com:8443 HTTP/2.0" {
			t.Fatalf("%q %v", got, err)
		}
	}
	if c := conns.Load(); c != 2 {
		t.Errorf("每个地址各用一条 HTTP/2 连接，实际开了 %d 条", c)
	}
	b.set("orders.internal", addrs...)
	if _, _, err := post(n.Client(), "https://orders.internal/x", "1"); err == nil || !strings.Contains(err.Error(), "x509") {
		t.Errorf("证书不是这个主机名的，应该拒绝：%v", err)
	}
}

func TestAddressesChange(t *testing.T) {
	one, two, three := serve(t, nil), serve(t, nil), serve(t, nil)
	n, b := network("orders", one.addr, two.addr)
	hit := func(times int) {
		for range times {
			if _, _, err := post(n.Client(), "http://orders/x", "1"); err != nil {
				t.Fatal(err)
			}
		}
	}
	hit(20)
	if b.asked != 1 {
		t.Errorf("30秒内只该查一次，查了 %d 次", b.asked)
	}
	p := n.pool("http", "orders", "80")
	kept := p.all[0]
	kept.busy++          // 有开始才有结束，不然处理中的请求数成了负的，请求会一直偏向它
	p.done(kept, broken) // 新增实例时，原来那些的表现要留着

	b.set("orders", one.addr, two.addr, three.addr)
	p.refresh(0)
	if hit(40); three.hits.Load() == 0 || !slices.Contains(p.all, kept) {
		t.Error("新增的实例没分到请求，或者丢了原来的记录")
	}

	b.set("orders") // 查不到时沿用上次的结果
	p.refresh(0)
	if hit(5); len(p.addrs()) != 3 {
		t.Errorf("%v", p.addrs())
	}

	// 实例全换了一批，还没到重新查的时候：连不上就马上重查，这个请求也不能失败。
	fresh := serve(t, nil)
	one.Close()
	two.Close()
	three.Close()
	p.each().CloseIdleConnections() // 不断开的话，请求可能正好写进刚断的旧连接。那样不知道对方收没收到，POST 本来就不该重发
	b.set("orders", fresh.addr)
	p.checked = time.Now().Add(-2 * time.Second)
	if hit(5); fresh.hits.Load() != 5 {
		t.Errorf("新的一批收到 %d 个", fresh.hits.Load())
	}
}

// TestStaleRefreshesInBackground 到时间了在后台重新查，不耽误手上的请求。
func TestStaleRefreshesInBackground(t *testing.T) {
	one, two := serve(t, nil), serve(t, nil)
	n, b := network("orders", one.addr)
	post(n.Client(), "http://orders/x", "1")
	b.set("orders", two.addr)
	p := n.pool("http", "orders", "80")
	p.mu.Lock()
	p.checked = time.Now().Add(-time.Minute)
	p.mu.Unlock()
	for range 200 {
		if post(n.Client(), "http://orders/x", "1"); two.hits.Load() > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Error("一直没用上新的地址")
}

// TestOneAddress 只有一台时按主机名直接连，和没有负载均衡一样。
func TestOneAddress(t *testing.T) {
	alive := serve(t, nil)
	n, _ := network("localhost")
	_, port, _ := net.SplitHostPort(alive.addr)
	if _, _, err := post(n.Client(), "http://localhost:"+port+"/x", "1"); err != nil || len(n.Backends()) != 0 {
		t.Errorf("%v %v", n.Backends(), err)
	}
	if _, _, err := post(Internal(), "http://localhost:"+port+"/x", "1"); err != nil {
		t.Error(err)
	}
}

// TestProxyDecides 设置了代理时，发给哪台由代理决定，也不用查地址。
func TestProxyDecides(t *testing.T) {
	proxy := serve(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.RequestURI) })
	n, b := network("orders", dead(t), dead(t))
	n.direct.Proxy = func(*http.Request) (*url.URL, error) { return url.Parse(proxy.URL) }
	if _, got, err := post(n.Client(), "http://orders/x", "1"); err != nil || got != "http://orders/x" || b.asked != 0 {
		t.Errorf("%q %v，查了 %d 次地址", got, err, b.asked)
	}
	if _, _, err := post(n.Client(), "http://169.254.169.254/latest", "1"); err == nil || !strings.Contains(err.Error(), "元数据") {
		t.Errorf("经过代理也不能访问元数据地址：%v", err)
	}
}

// TestResolvedMetadata 主机名指向元数据地址也不行。
func TestResolvedMetadata(t *testing.T) {
	n, _ := network("orders", "169.254.169.254:80", "169.254.169.254:81")
	if _, _, err := post(n.Client(), "http://orders/x", "1"); err == nil || !strings.Contains(err.Error(), "元数据") {
		t.Errorf("%v", err)
	}
}

func TestMesh(t *testing.T) {
	sidecar := serve(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Join([]string{r.Host, r.Header.Get("X-Service"), r.Header.Get("X-Caller"), r.Header.Get("X-Key")}, " "))
	})
	away := serve(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "直接连接 "+r.Header.Get("X-Service"))
	})
	b := &book{addrs: map[string][]string{"sso.corp.example.com": {away.addr}}}
	n := NewNetwork(b, &Mesh{Addr: sidecar.addr, Headers: map[string]string{"X-Service": "{host}", "X-Caller": "gw"}, Bypass: ".corp.example.com"})
	req, _ := http.NewRequest("GET", "http://orders:8080/x", nil)
	req.Header.Set("X-Key", "k")
	res, err := n.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if got, _ := io.ReadAll(res.Body); string(got) != "orders:8080 orders gw k" || b.asked != 0 {
		t.Errorf("得到 %q，查了 %d 次地址", got, b.asked)
	}
	if len(req.Header) != 1 {
		t.Errorf("不能改动调用方的请求：%v", req.Header)
	}
	if _, got, err := post(n.Client(), "http://sso.corp.example.com/x", "1"); err != nil || got != "直接连接 " {
		t.Errorf("%q %v", got, err)
	}
	if _, _, err := post(n.Client(), "http://169.254.169.254/latest", "1"); err == nil || !strings.Contains(err.Error(), "元数据") {
		t.Errorf("不能借网格去访问元数据地址：%v", err)
	}
}
