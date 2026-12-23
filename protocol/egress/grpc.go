package egress

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	_ "google.golang.org/grpc/health" // 注册健康检查，服务配置里才能打开
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/status"
)

// GRPC 让 gRPC 走同一个网络：同样的地址、同样的限制。请求轮流发给每个地址，连接由 gRPC 自己维护。
func (n *Network) GRPC() []grpc.DialOption {
	opts := []grpc.DialOption{
		grpc.WithResolvers(grpcResolver{n}),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			if n.mesh != nil && addr == n.mesh.Addr {
				return toMesh.DialContext(ctx, "tcp", addr)
			}
			c, err := inside.DialContext(ctx, "tcp", addr)
			if !errors.Is(err, context.Canceled) {
				n.dialed(addr, err == nil)
			}
			return c, err
		}),
	}
	if n.mesh == nil {
		return opts
	}
	label := func(ctx context.Context, cc *grpc.ClientConn) context.Context {
		target := cc.Target()
		target = target[strings.LastIndexByte(target, '/')+1:]
		if !n.meshes(&url.URL{Scheme: "http", Host: target}) {
			return ctx
		}
		host, _ := split(target)
		for name, value := range n.mesh.headers(host) {
			ctx = metadata.AppendToOutgoingContext(ctx, name, value)
		}
		return ctx
	}
	return append(opts,
		grpc.WithChainUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, next grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			return next(label(ctx, cc), method, req, reply, cc, opts...)
		}),
		grpc.WithChainStreamInterceptor(func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, next grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
			return next(label(ctx, cc), desc, cc, method, opts...)
		}))
}

// dialed 记下 gRPC 连某个地址的结果，只用来监控。连不上的地址 gRPC 自己会避开，最多隔两分多钟重连一次。
func (n *Network) dialed(addr string, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for key, p := range n.pools {
		if !strings.HasPrefix(key, "grpc:") {
			continue
		}
		p.mu.Lock()
		for _, a := range p.all {
			if a.addr != addr {
				continue
			}
			if a.until = (time.Time{}); !ok {
				a.until = time.Now().Add(3 * time.Minute)
			}
		}
		p.mu.Unlock()
	}
}

// split 拆开主机名和端口。没写端口时按 gRPC 的习惯用443。
func split(target string) (host, port string) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return target, "443"
	}
	return host, port
}

// grpcResolver 顶替 gRPC 自带的域名解析。自带的那个只在断线时才重新查，后来新增的实例一直分不到请求。
type grpcResolver struct{ n *Network }

func (grpcResolver) Scheme() string { return "dns" }

func (r grpcResolver) Build(t resolver.Target, cc resolver.ClientConn, opts resolver.BuildOptions) (resolver.Resolver, error) {
	target := t.Endpoint()
	host, port := split(target)
	ctx, stop := context.WithCancel(context.Background())
	w := &watch{target: target, cc: cc, opts: opts, stop: stop, wake: make(chan struct{}, 1)}
	ip, notIP := netip.ParseAddr(host)
	switch {
	case notIP == nil && isMetadata(ip):
		cc.ReportError(errMetadata)
	case r.n.meshes(&url.URL{Scheme: "http", Host: target}):
		w.publish(ctx, []string{r.n.mesh.Addr})
	case notIP == nil:
		w.publish(ctx, []string{target})
	default:
		go w.follow(ctx, r.n.pool("grpc", host, port))
	}
	return w, nil
}

// watch 盯着一个服务的地址，有变化就告诉 gRPC。
type watch struct {
	target string
	cc     resolver.ClientConn
	opts   resolver.BuildOptions
	stop   func()
	wake   chan struct{}

	sent   []string // 上次告诉 gRPC 的地址
	health *bool    // 服务有没有健康检查，空表示还不知道
}

func (w *watch) Close() { w.stop() }

// ResolveNow 在断线时被 gRPC 调用。
func (w *watch) ResolveNow(resolver.ResolveNowOptions) {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *watch) follow(ctx context.Context, p *pool) {
	for wait := p.every; ; wait = min(p.every, time.Second) { // 断线时要重新查，但不能一直查
		p.refresh(wait)
		all := p.addrs()
		if len(all) == 0 {
			all = []string{w.target} // 按主机名连，由拨号时去解析
		}
		w.publish(ctx, all)
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		case <-time.After(p.every):
		}
	}
}

const (
	roundRobin  = `{"loadBalancingConfig":[{"round_robin":{}}]}`
	withHealth  = `{"loadBalancingConfig":[{"round_robin":{}}],"healthCheckConfig":{"serviceName":""}}`
	healthLimit = 3 * time.Second
)

func (w *watch) publish(ctx context.Context, all []string) {
	knew := w.health != nil
	config := roundRobin
	if len(all) > 1 && w.checksHealth(ctx, all) { // 只有一台时没有别的可换，移出它只会更糟
		config = withHealth
	}
	if slices.Equal(all, w.sent) && knew == (w.health != nil) {
		return
	}
	w.sent = all
	state := resolver.State{ServiceConfig: w.cc.ParseServiceConfig(config)}
	for _, addr := range all {
		state.Endpoints = append(state.Endpoints, resolver.Endpoint{Addresses: []resolver.Address{{Addr: addr}}})
	}
	w.cc.UpdateState(state)
}

// checksHealth 先问一台实例有没有健康检查。gRPC 只把“没实现”当成正常，而有的服务要登录才能查，
// 有的不认识空的服务名，直接打开的话，这些服务就一个请求也收不到了。
func (w *watch) checksHealth(ctx context.Context, all []string) bool {
	ctx, cancel := context.WithTimeout(ctx, healthLimit)
	defer cancel()
	for _, addr := range all {
		if w.health != nil {
			break
		}
		w.ask(ctx, addr)
	}
	return w.health != nil && *w.health
}

func (w *watch) ask(ctx context.Context, addr string) {
	ctx, cancel := context.WithTimeout(ctx, healthLimit/3)
	defer cancel()
	cc, err := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(w.opts.DialCreds), grpc.WithAuthority(w.opts.Authority), grpc.WithContextDialer(w.opts.Dialer))
	if err != nil {
		return
	}
	defer cc.Close()
	res := &healthpb.HealthCheckResponse{}
	s, err := healthpb.NewHealthClient(cc).Watch(ctx, &healthpb.HealthCheckRequest{})
	if err == nil {
		res, err = s.Recv()
	}
	if c := status.Code(err); c == codes.Unavailable || c == codes.DeadlineExceeded || c == codes.Canceled {
		return // 没连上，换一台问
	}
	has := res.GetStatus() == healthpb.HealthCheckResponse_SERVING || res.GetStatus() == healthpb.HealthCheckResponse_NOT_SERVING
	w.health = &has
}
