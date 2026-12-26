package main

import (
	"mcp-gateway/control"
	"mcp-gateway/discovery"
	"mcp-gateway/gateway"
	"mcp-gateway/protocol/egress"
	"mcp-gateway/protocol/grpcapi"
	"mcp-gateway/protocol/httpapi"
	"mcp-gateway/protocol/mcpproxy"
	"mcp-gateway/web"
)

// registered 是一种能接的协议：怎么调用它，以及界面上怎么让人填。
type registered struct {
	gateway.Protocol
	web.ProtocolInfo
}

// registry 注册所有协议。要加一种，就写一个包实现 gateway.Protocol，再在这里加一项，别处都不用改。
// 名字带 -ext 的给第三方服务用，不许访问内网地址。
func registry(services *egress.Network) []registered {
	baseURL := []web.OptionInfo{{Name: "baseURL", Title: "接口地址（Base URL）", Hint: "调用工具时的请求地址。可先留空，点击「预览」后从接口定义中选择。"}}
	const openAPI = "支持 JSON 和 YAML 格式的 OpenAPI 3.x、Swagger 2.0 文档"
	return []registered{
		{httpapi.New(services.Client()), web.ProtocolInfo{ID: "http", Title: "内部 HTTP 接口（OpenAPI、Swagger）", URLHint: "http://orders.internal:8080/openapi.json", Document: openAPI, Options: baseURL}},
		{httpapi.New(egress.Public()), web.ProtocolInfo{ID: "http-ext", Title: "第三方 HTTP 接口（OpenAPI、Swagger）", URLHint: "https://api.example.com/openapi.json", Document: openAPI, Options: baseURL}},
		{grpcapi.New(services.Client(), services.GRPC()...), web.ProtocolInfo{ID: "grpc", Title: "gRPC 服务", URLHint: "orders.internal:9090", Document: "支持由 protoc --include_imports --descriptor_set_out 生成的描述符文件。服务已启用反射时，无需上传", Binary: true,
			Options: []web.OptionInfo{{Name: "tls", Title: "启用 TLS", Hint: "上游服务使用 TLS 时，需开启。", Bool: true},
				{Name: "descriptor", Title: "描述符文件地址", Hint: "服务未启用反射时，从该地址下载描述符文件。"}}}},
		{mcpproxy.New(services.Client()), web.ProtocolInfo{ID: "mcp", Title: "内部 MCP Server", URLHint: "http://notes.internal:8080/mcp", Options: []web.OptionInfo{}}},
		{mcpproxy.New(egress.Public()), web.ProtocolInfo{ID: "mcp-ext", Title: "第三方 MCP Server", URLHint: "https://mcp.example.com/mcp", Options: []web.OptionInfo{}}},
	}
}

// finder 是服务发现的一种来源：怎么去找，以及界面上怎么让人填。
type finder struct {
	discovery.Finder
	web.FinderInfo
}

// finders 注册能去哪些地方找服务。要接别的系统，例如公司自己的接口仓库，实现 discovery.Finder，再在这里加一项。
func finders(services *egress.Network) []finder {
	return []finder{
		{discovery.Catalog(services.Client(), false), web.FinderInfo{ID: "catalog", Title: "内部服务目录", Hint: "定期同步服务目录中的服务，支持网关目录格式和 RFC 9727。", URLHint: "http://catalog.internal/services.json"}},
		{discovery.Kubernetes(discovery.InCluster()), web.FinderInfo{ID: "kubernetes", Title: "Kubernetes", Hint: "定期同步网关所在集群中带有标签 mcp-gateway/expose=true 的 Service。", Namespaces: true}},
		{nil, web.FinderInfo{ID: control.Register, Title: "服务自注册", Hint: "服务启动后，使用注册令牌定期向网关注册自己的地址。"}},
		{discovery.Catalog(egress.Public(), true), web.FinderInfo{ID: "catalog-ext", Title: "第三方服务目录", Hint: "定期同步服务目录中的服务，支持网关目录格式和 RFC 9727。", URLHint: "https://api.example.com/.well-known/api-catalog"}},
	}
}

func protocols(services *egress.Network) map[string]gateway.Protocol {
	all := map[string]gateway.Protocol{}
	for _, r := range registry(services) {
		all[r.ID] = r.Protocol
	}
	return all
}
