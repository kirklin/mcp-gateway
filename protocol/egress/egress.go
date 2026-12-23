// Package egress 管网关怎么连到后端：能访问哪些地址，有多台实例时怎么分配，有服务网格时怎么交给它。
package egress

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// Internal 用来访问自己公司的服务。不经过服务网格，登录和获取凭证用它；调用工具时用 Network。
func Internal() *http.Client {
	return NewNetwork(DNS{}, nil).Client()
}

// inside 能访问内网，但不能访问链路本地地址：云主机的元数据服务在 169.254.169.254，
// 谁能让网关去读它，谁就能拿到这台机器的云账号权限。
var inside = &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return err
	}
	if isMetadata(ap.Addr()) {
		return errMetadata
	}
	return nil
}}

var (
	errMetadata = errors.New("无法访问云主机的元数据地址")
	metadataV6  = netip.MustParseAddr("fd00:ec2::254")
)

func isMetadata(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLinkLocalUnicast() || ip == metadataV6
}

// Public 用来访问第三方服务，拒绝连接内网地址。
//
// 第三方可以随时把自己的域名解析到内网，借网关去访问内部系统。
// 所以要在域名解析之后、建立连接之前，检查真正要连的 IP。
func Public() *http.Client {
	t := transport()
	t.Proxy = nil // 走代理就看不到真正的 IP 了
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(addr)
		if err != nil {
			return err
		}
		if !isPublic(ap.Addr()) {
			return fmt.Errorf("第三方服务的地址指向内网（%s），无法访问", ap.Addr())
		}
		return nil
	}}).DialContext
	return client(t)
}

var internal = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // 运营商级 NAT，云厂商内网也常用
	netip.MustParsePrefix("64:ff9b::/96"),  // 这两段 IPv6 里可以藏一个内网 IPv4
	netip.MustParsePrefix("2002::/16"),
}

func isPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range internal {
		if p.Contains(ip) {
			return false
		}
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// transport 是两种客户端共同的底子。Go 默认对每台主机只留 2 条空闲连接，并发一高就会
// 不停地新建、关闭连接，慢不说，还会把端口用光。
func transport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns, t.MaxIdleConnsPerHost = 0, 256
	return t
}

// client 只跟随同一个站点内的跳转。跳去别的主机，会把凭证也带过去。
func client(t http.RoundTripper) *http.Client {
	return &http.Client{Transport: t, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		from := via[0]
		if len(via) > 3 || req.Method != from.Method || req.URL.Scheme != from.URL.Scheme || req.URL.Host != from.URL.Host {
			return http.ErrUseLastResponse
		}
		return nil
	}}
}
