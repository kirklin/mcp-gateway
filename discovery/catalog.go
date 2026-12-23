package discovery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	"mcp-gateway/gateway"
)

// Catalog 从一个网址读服务目录，认两种格式：
//
//   - {"services": [{"name": "orders", "protocol": "http", "url": "http://orders.internal/openapi.json",
//     "options": {"baseURL": "http://orders.internal"}, "owners": ["role:team-orders"]}]}
//   - RFC 9727 的 API 目录，通常在 /.well-known/api-catalog
//
// external 表示目录是第三方的：里面的服务也都按第三方服务接，不许访问内网。不然对方在目录里
// 写一个内网地址，就能借网关去读公司内部的系统。
func Catalog(client *http.Client, external bool) Finder { return &catalog{client, external} }

type catalog struct {
	client   *http.Client
	external bool
}

type link struct {
	Href  string `json:"href"`
	Type  string `json:"type"`
	Title string `json:"title"`
}

func (c *catalog) Find(ctx context.Context, q Query) ([]Entry, []string, error) {
	base, err := url.Parse(q.URL)
	if err != nil {
		return nil, nil, err
	}
	raw, err := gateway.Fetch(ctx, c.client, q.URL, q.Credential, "application/linkset+json, application/json")
	if errors.Is(err, gateway.ErrUnauthorized) || errors.Is(err, gateway.StatusError(http.StatusForbidden)) {
		return nil, nil, errors.New("无权访问服务目录，请检查凭证")
	} else if err != nil {
		return nil, nil, err
	}
	var doc struct {
		Services *[]struct {
			ID string `json:"id"`
			Entry
		} `json:"services"`
		Linkset *[]struct {
			Anchor  string `json:"anchor"`
			Desc    []link `json:"service-desc"`
			Catalog []link `json:"api-catalog"`
		} `json:"linkset"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, fmt.Errorf("服务目录格式错误：%w", err)
	}
	if doc.Services == nil && doc.Linkset == nil {
		return nil, nil, errors.New("该地址不是服务目录，请检查地址")
	}
	var all []Entry
	var skipped []string
	if doc.Services != nil {
		for _, s := range *doc.Services {
			s.Key = cmp.Or(s.ID, s.Key, s.Name)
			if s.Protocol != "grpc" { // gRPC 的地址是 主机:端口，不是网址
				s.URL = resolve(base, s.URL)
			}
			all = append(all, s.Entry)
		}
	}
	if doc.Linkset != nil {
		for _, l := range *doc.Linkset {
			e := Entry{Key: resolve(base, l.Anchor), Protocol: "http"}
			switch desc := readable(l.Desc); {
			case len(l.Catalog) > 0:
				skipped = append(skipped, l.Anchor+"：暂不支持目录中的目录，请单独添加")
				continue
			case desc == nil:
				skipped = append(skipped, l.Anchor+"：未提供可用的接口定义")
				continue
			default:
				e.Name, e.URL = cmp.Or(desc.Title, nameOf(e.Key)), resolve(base, desc.Href)
				e.Options = map[string]string{"baseURL": strings.TrimRight(e.Key, "/")}
			}
			all = append(all, e)
		}
	}
	if !c.external {
		return all, skipped, nil
	}
	kept := all[:0]
	for _, e := range all {
		switch e.Protocol = strings.TrimSuffix(e.Protocol, "-ext"); e.Protocol {
		case "http", "mcp":
			e.Protocol += "-ext"
			kept = append(kept, e)
		default:
			skipped = append(skipped, e.Name+"：第三方服务暂不支持该协议类型")
		}
	}
	return kept, skipped, nil
}

func resolve(base *url.URL, ref string) string {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil || ref == "" {
		return ref
	}
	return base.ResolveReference(u).String()
}

// readable 挑出网关能读的接口定义。同一个接口可能有好几种格式的说明。
func readable(all []link) *link {
	for _, l := range all {
		if kind := strings.ToLower(l.Type); l.Href != "" && (kind == "" || strings.Contains(kind, "json") || strings.Contains(kind, "yaml") || strings.Contains(kind, "openapi")) {
			return &l
		}
	}
	return nil
}

// nameOf 从接口地址里取一个像样的名称：最后一段路径，没有就用主机名。
func nameOf(addr string) string {
	u, err := url.Parse(addr)
	if err != nil {
		return addr
	}
	if last := path.Base(u.Path); last != "." && last != "/" {
		return last
	}
	return u.Hostname()
}
