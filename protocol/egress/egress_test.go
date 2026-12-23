package egress

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestIsPublic(t *testing.T) {
	for ip, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "0.0.0.0": false, "0.1.2.3": false, "224.0.0.1": false, "::1": false, "::": false,
		"fd00::1": false, "fe80::1": false, "::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "2002:a00:1::": false,
	} {
		if got := isPublic(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s：得到 %v", ip, got)
		}
	}
}

func TestPublicRefusesInternal(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()
	for _, url := range []string{srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)} {
		if _, err := Public().Get(url); err == nil || !strings.Contains(err.Error(), "指向内网") {
			t.Errorf("%s 应该被拒绝：%v", url, err)
		}
	}
	if hit {
		t.Error("请求已经发到内网了")
	}
	if _, err := Internal().Get(srv.URL); err != nil {
		t.Errorf("内部客户端应该能访问：%v", err)
	}
}

func TestRedirects(t *testing.T) {
	leaked := ""
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { leaked = r.Header.Get("X-Api-Key") }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL, http.StatusFound)
		case "/near":
			http.Redirect(w, r, "/ok", http.StatusFound)
		}
	}))
	defer srv.Close()
	for path, want := range map[string]int{"/away": 302, "/near": 200} {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		req.Header.Set("X-Api-Key", "secret")
		if res, err := Internal().Do(req); err != nil || res.StatusCode != want {
			t.Errorf("%s：%v %v", path, res, err)
		}
	}
	if leaked != "" {
		t.Error("凭证跟着跳转泄露给了别的主机")
	}
}

func TestInternalBlocksMetadata(t *testing.T) {
	for _, u := range []string{"http://169.254.169.254/latest/meta-data/", "http://[::ffff:169.254.169.254]/", "http://[fd00:ec2::254]/"} {
		if _, err := Internal().Get(u); err == nil || !strings.Contains(err.Error(), "元数据") {
			t.Errorf("%s 应该被拒绝：%v", u, err)
		}
	}
}

// TestReusesConnections 并发高的时候也要重复用连接，不能每次调用都新建一条。
func TestReusesConnections(t *testing.T) {
	const parallel = 50
	var opened atomic.Int32
	var together sync.WaitGroup // 等这一轮的请求都到齐了再一起回答，保证真的是同时的
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		together.Done()
		together.Wait()
		io.WriteString(w, "ok")
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			opened.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	c := Internal()
	for range 3 {
		together.Add(parallel)
		var all sync.WaitGroup
		for range parallel {
			all.Go(func() {
				res, err := c.Get(srv.URL)
				if err != nil {
					t.Error(err)
					return
				}
				io.Copy(io.Discard, res.Body)
				res.Body.Close()
			})
		}
		all.Wait()
	}
	if n := opened.Load(); n > parallel {
		t.Errorf("同时只有 %d 个请求，却开了 %d 条连接", parallel, n)
	}
}
