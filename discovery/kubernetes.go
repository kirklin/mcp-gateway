package discovery

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"mcp-gateway/gateway"
)

// Cluster 是网关所在的 Kubernetes 集群。
type Cluster struct {
	Addr  string // API 服务器的地址。空表示网关不在集群里
	Token string // 服务账号的令牌文件。令牌会定期更换，所以每次都重新读
	CA    string // 集群的根证书文件
}

// InCluster 找到网关所在的集群。这些环境变量和文件是 Kubernetes 放进容器的。
func InCluster() Cluster {
	const dir = "/var/run/secrets/kubernetes.io/serviceaccount/"
	c := Cluster{Token: dir + "token", CA: dir + "ca.crt"}
	if host := os.Getenv("KUBERNETES_SERVICE_HOST"); host != "" {
		c.Addr = "https://" + net.JoinHostPort(host, cmp.Or(os.Getenv("KUBERNETES_SERVICE_PORT"), "443"))
	}
	return c
}

// Kubernetes 找集群里愿意接入的服务。服务的负责人给 Service 加上标签 mcp-gateway/expose=true，就会被找到。
//
// 其他信息写在注解里，都可以不写：
//
//	mcp-gateway/protocol   http、grpc 或 mcp。不写的话看端口的名称
//	mcp-gateway/port       端口的名称或号码。只有一个端口时不用写
//	mcp-gateway/path       接口定义的路径，默认 /openapi.json；MCP Server 的路径，默认 /mcp
//	mcp-gateway/base-path  调用接口时加在前面的路径
//	mcp-gateway/tls        true 表示用 TLS 连接
//	mcp-gateway/name       名称，默认和 Service 相同
//	mcp-gateway/owners     负责人，用逗号分隔，例如 role:team-orders
//	mcp-gateway/description
func Kubernetes(c Cluster) Finder { return c }

const annotation = "mcp-gateway/"

func (c Cluster) Find(ctx context.Context, q Query) ([]Entry, []string, error) {
	if c.Addr == "" {
		return nil, nil, errors.New("网关未在 Kubernetes 中运行")
	}
	token, err := os.ReadFile(c.Token)
	if err != nil {
		return nil, nil, errors.New("未找到 ServiceAccount 令牌，请检查部署配置")
	}
	ca, err := os.ReadFile(c.CA)
	if err != nil {
		return nil, nil, errors.New("未找到集群 CA 证书，请检查部署配置")
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	cred := gateway.Credential{Header: http.Header{"Authorization": {"Bearer " + strings.TrimSpace(string(token))}}}

	paths := []string{"/api/v1/services"}
	if len(q.Namespaces) > 0 {
		paths = nil
		for _, ns := range q.Namespaces {
			paths = append(paths, "/api/v1/namespaces/"+url.PathEscape(ns)+"/services")
		}
	}
	var all []Entry
	var skipped []string
	for _, p := range paths {
		for next := ""; ; {
			query := url.Values{"labelSelector": {annotation + "expose=true"}, "limit": {"500"}}
			if next != "" {
				query.Set("continue", next)
			}
			raw, err := gateway.Fetch(ctx, client, c.Addr+p+"?"+query.Encode(), cred, "application/json")
			if errors.Is(err, gateway.ErrUnauthorized) || errors.Is(err, gateway.StatusError(http.StatusForbidden)) {
				return nil, nil, errors.New("无权读取 Kubernetes Service，请为网关的 ServiceAccount 添加权限")
			} else if err != nil {
				return nil, nil, err
			}
			var page struct {
				Metadata struct {
					Continue string `json:"continue"`
				} `json:"metadata"`
				Items []service `json:"items"`
			}
			if err := json.Unmarshal(raw, &page); err != nil {
				return nil, nil, fmt.Errorf("解析 Kubernetes 响应失败：%w", err)
			}
			for _, s := range page.Items {
				e, err := s.entry()
				if err != nil {
					skipped = append(skipped, s.Metadata.Namespace+"/"+s.Metadata.Name+"："+err.Error())
					continue
				}
				all = append(all, e)
			}
			if next = page.Metadata.Continue; next == "" {
				break
			}
		}
	}
	return all, skipped, nil
}

type service struct {
	Metadata struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Ports []port `json:"ports"`
	} `json:"spec"`
}

type port struct {
	Name        string `json:"name"`
	Port        int    `json:"port"`
	AppProtocol string `json:"appProtocol"`
}

// is 看端口的名称或协议是不是某一种。按 Kubernetes 的习惯，端口叫 http、http-api、grpc 之类。
func (p port) is(kind string) bool {
	return p.Name == kind || strings.HasPrefix(p.Name, kind+"-") || strings.EqualFold(p.AppProtocol, kind)
}

func (s service) entry() (Entry, error) {
	note := func(name string) string { return strings.TrimSpace(s.Metadata.Annotations[annotation+name]) }
	e := Entry{
		Key:         s.Metadata.Namespace + "/" + s.Metadata.Name,
		Name:        cmp.Or(note("name"), s.Metadata.Name),
		Description: note("description"),
		Protocol:    strings.ToLower(note("protocol")),
		Options:     map[string]string{},
	}
	if owners := note("owners"); owners != "" {
		e.Owners = strings.Split(owners, ",")
	}
	p, err := s.port(note("port"), e.Protocol)
	if err != nil {
		return e, err
	}
	if e.Protocol == "" {
		if e.Protocol = "http"; p.is("grpc") {
			e.Protocol = "grpc"
		} else if p.is("mcp") {
			e.Protocol = "mcp"
		}
	}
	secure := p.is("https") || p.Port == 443
	if v := note("tls"); v != "" {
		if secure, err = strconv.ParseBool(v); err != nil {
			return e, fmt.Errorf("注解 %stls 的值%q无效，请使用 true 或 false", annotation, v)
		}
	}
	// 只写到 .svc 为止：集群的域名可以改，证书上写的也多是这个。
	host := s.Metadata.Name + "." + s.Metadata.Namespace + ".svc"
	scheme, usual := "http", 80
	if secure {
		scheme, usual = "https", 443
	}
	origin := scheme + "://" + host
	if p.Port != usual {
		origin += ":" + strconv.Itoa(p.Port)
	}
	switch e.Protocol {
	case "http":
		e.URL, e.Options["baseURL"] = origin+rooted(cmp.Or(note("path"), "/openapi.json")), origin+strings.TrimRight(rooted(note("base-path")), "/")
	case "mcp":
		e.URL = origin + rooted(cmp.Or(note("path"), "/mcp"))
	case "grpc":
		if e.URL = host + ":" + strconv.Itoa(p.Port); secure {
			e.Options["tls"] = "true"
		}
	default:
		return e, fmt.Errorf("注解 %sprotocol 的值%q无效，请使用 http、grpc 或 mcp", annotation, e.Protocol)
	}
	return e, nil
}

func (s service) port(want, protocol string) (port, error) {
	ports := s.Spec.Ports
	if want != "" {
		for _, p := range ports {
			if p.Name == want || strconv.Itoa(p.Port) == want {
				return p, nil
			}
		}
		return port{}, fmt.Errorf("没有端口%q，请检查注解 %sport", want, annotation)
	}
	if len(ports) > 1 {
		kinds := []string{protocol}
		if protocol == "" {
			kinds = []string{"http", "https", "grpc", "mcp"}
		}
		ports = slices.DeleteFunc(slices.Clone(ports), func(p port) bool { return !slices.ContainsFunc(kinds, p.is) })
	}
	if len(ports) != 1 {
		return port{}, fmt.Errorf("无法确定端口，请使用注解 %sport 指定", annotation)
	}
	return ports[0], nil
}

func rooted(p string) string {
	if p == "" || strings.HasPrefix(p, "/") {
		return p
	}
	return "/" + p
}
