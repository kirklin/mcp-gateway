package egress

import (
	"context"
	"io"
	"log"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

var quiet = log.New(io.Discard, "", 0)

// remote 是一台 gRPC 实例，记着收到了几个请求和最后一个的请求头。
type remote struct {
	addr string
	hits atomic.Int32
	last atomic.Pointer[metadata.MD]
	*grpc.Server
}

const ping = "/demo.Demo/Ping"

func serveGRPC(t *testing.T, addr string, setup func(*grpc.Server), opts ...grpc.ServerOption) *remote {
	r := &remote{Server: grpc.NewServer(opts...)}
	r.RegisterService(&grpc.ServiceDesc{ServiceName: "demo.Demo", HandlerType: (*any)(nil), Methods: []grpc.MethodDesc{{MethodName: "Ping",
		Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
			md, _ := metadata.FromIncomingContext(ctx)
			r.hits.Add(1)
			r.last.Store(&md)
			return &emptypb.Empty{}, dec(&emptypb.Empty{})
		}}}}, nil)
	if setup != nil {
		setup(r.Server)
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	r.addr = l.Addr().String()
	go r.Serve(l)
	t.Cleanup(r.Stop)
	return r
}

func dialGRPC(t *testing.T, n *Network, target string) func() error {
	cc, err := grpc.NewClient(target, append(n.GRPC(), grpc.WithTransportCredentials(insecure.NewCredentials()))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	return func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		return cc.Invoke(ctx, ping, &emptypb.Empty{}, &emptypb.Empty{})
	}
}

// until 反复调用，直到条件成立。
func until(t *testing.T, call func() error, ok func() bool, why string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); {
		if time.Now().After(deadline) {
			t.Fatal(why)
		}
		if err := call(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGRPCBalances(t *testing.T) {
	t.Parallel()
	one, two := serveGRPC(t, "127.0.0.1:0", nil), serveGRPC(t, "127.0.0.1:0", nil)
	n, b := network("orders", one.addr, two.addr)
	n.every = 10 * time.Millisecond
	call := dialGRPC(t, n, "orders:9090")
	until(t, call, func() bool { return one.hits.Load() > 5 && two.hits.Load() > 5 }, "两台都要分到请求")
	if got := (*one.last.Load())[":authority"]; len(got) != 1 || got[0] != "orders:9090" {
		t.Errorf(":authority 要保持原来的服务名：%v", got)
	}

	three := serveGRPC(t, "127.0.0.1:0", nil) // 谁也没断线，新增的实例也要用上
	b.set("orders", one.addr, two.addr, three.addr)
	until(t, call, func() bool { return three.hits.Load() > 5 }, "新增的实例没有分到请求")

	two.Stop()
	before := one.hits.Load()
	until(t, func() error { call(); return nil }, func() bool { return n.Backends()[0].Out == 1 }, "停掉的实例要算成移出")
	until(t, call, func() bool { return one.hits.Load() > before+5 }, "剩下的实例要照常工作")
	if b := n.Backends()[0]; b.Host != "orders:9090" || b.OK != 2 {
		t.Errorf("%+v", b)
	}
}

// TestGRPCHealth 有健康检查的，只发给正常的实例；没有的、不让查的、不认识空服务名的，都当成正常。
func TestGRPCHealth(t *testing.T) {
	t.Parallel()
	t.Run("不正常的不发", func(t *testing.T) {
		t.Parallel()
		var checks [2]*health.Server
		var all [2]*remote
		for i := range all {
			checks[i] = health.NewServer()
			all[i] = serveGRPC(t, "127.0.0.1:0", func(s *grpc.Server) { healthpb.RegisterHealthServer(s, checks[i]) })
		}
		checks[0].SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
		n, _ := network("orders", all[0].addr, all[1].addr)
		call := dialGRPC(t, n, "orders:9090")
		until(t, call, func() bool { return all[1].hits.Load() > 20 }, "正常的实例没有分到请求")
		if hits := all[0].hits.Load(); hits > 0 {
			t.Errorf("不正常的实例收到 %d 个请求", hits)
		}
		checks[0].SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
		until(t, call, func() bool { return all[0].hits.Load() > 5 }, "恢复后要重新分到请求")
	})
	for name, setup := range map[string]struct {
		setup func(*grpc.Server)
		opts  []grpc.ServerOption
	}{
		"没有": {},
		"不让查": {func(s *grpc.Server) { healthpb.RegisterHealthServer(s, health.NewServer()) }, []grpc.ServerOption{
			grpc.StreamInterceptor(func(any, grpc.ServerStream, *grpc.StreamServerInfo, grpc.StreamHandler) error {
				return status.Error(codes.Unauthenticated, "请登录")
			})}},
		"不认识空服务名": {func(s *grpc.Server) {
			h := health.NewServer()
			h.SetServingStatus("", healthpb.HealthCheckResponse_SERVICE_UNKNOWN)
			healthpb.RegisterHealthServer(s, h)
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			one, two := serveGRPC(t, "127.0.0.1:0", setup.setup, setup.opts...), serveGRPC(t, "127.0.0.1:0", setup.setup, setup.opts...)
			n, _ := network("orders", one.addr, two.addr)
			until(t, dialGRPC(t, n, "orders:9090"), func() bool { return one.hits.Load() > 5 && two.hits.Load() > 5 }, "两台都要分到请求")
		})
	}
}

// TestGRPCOneAddress 只有一台时按主机名连；它重启之后要能接着用。
func TestGRPCOneAddress(t *testing.T) {
	t.Parallel()
	one := serveGRPC(t, "127.0.0.1:0", nil)
	n, _ := network("localhost")
	_, port, _ := net.SplitHostPort(one.addr)
	call := dialGRPC(t, n, "localhost:"+port)
	if err := call(); err != nil {
		t.Fatal(err)
	}
	one.Stop()
	if err := call(); status.Code(err) != codes.Unavailable {
		t.Errorf("服务停了应该报错：%v", err)
	}
	again := serveGRPC(t, one.addr, nil)
	until(t, func() error { call(); return nil }, func() bool { return again.hits.Load() > 0 }, "服务重启后连不上")
}

func TestGRPCErrors(t *testing.T) {
	t.Parallel()
	n, _ := network("orders") // 除了 orders 都查不到，这时按主机名直接连
	_, port, _ := net.SplitHostPort(dead(t))
	for target, want := range map[string]string{
		"localhost:" + port:      "connection refused",
		dead(t):                  "connection refused",
		"169.254.169.254:80":     "元数据",
		"[fd00:ec2::254]:80":     "元数据",
		"::ffff:169.254.169.254": "元数据",
	} {
		if err := dialGRPC(t, n, target)(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s：%v", target, err)
		}
	}
}

func TestGRPCMesh(t *testing.T) {
	t.Parallel()
	sidecar, away := serveGRPC(t, "127.0.0.1:0", nil), serveGRPC(t, "127.0.0.1:0", nil)
	b := &book{addrs: map[string][]string{"billing.corp.example.com": {away.addr}}}
	n := NewNetwork(b, &Mesh{Addr: sidecar.addr, Headers: map[string]string{"X-Service": "{host}"}, Bypass: ".corp.example.com"})
	if err := dialGRPC(t, n, "orders:9090")(); err != nil {
		t.Fatal(err)
	}
	if md := *sidecar.last.Load(); md[":authority"][0] != "orders:9090" || strings.Join(md["x-service"], "") != "orders" || b.asked != 0 {
		t.Errorf("%v，查了 %d 次地址", md, b.asked)
	}
	if err := dialGRPC(t, n, "billing.corp.example.com:9090")(); err != nil {
		t.Fatal(err)
	}
	if md := away.last.Load(); md == nil || len((*md)["x-service"]) != 0 {
		t.Errorf("不经过网格的服务要直接连，也不加请求头：%v", md)
	}
	if err := dialGRPC(t, n, "169.254.169.254:80")(); err == nil || !strings.Contains(err.Error(), "元数据") {
		t.Errorf("不能借网格去访问元数据地址：%v", err)
	}
}
