# MCP 网关

[English](README.md) | 简体中文

把已有的 HTTP、gRPC 接口变成智能体（AI agent）能用的 MCP 工具。

<picture>
  <source media="(max-width: 600px) and (prefers-color-scheme: dark)" srcset="docs/images/gateway-dark-phone.zh-CN.svg">
  <source media="(max-width: 600px)" srcset="docs/images/gateway-light-phone.zh-CN.svg">
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/gateway-dark.zh-CN.svg">
  <img src="docs/images/gateway-light.zh-CN.svg" width="100%" alt="一次发布服务的调用从智能体出发，依次经过网关的认证、授权、限流、凭证和确认，到达 HTTP 接口。没有权限的调用在授权时被拒绝。MCP Server 和 gRPC 服务的调用经过同样的流程">
</picture>

## 特性

- **后端无需改造**：根据 OpenAPI、Swagger 或 gRPC 反射自动生成工具，也可以代理已有的 MCP Server。
- **审核后发布**：工具经过安全扫描和人工审核才能上线。每个 MCP Server 单独发布，随时可以回滚。
- **细粒度授权**：支持企业 SSO，可以按用户、角色和智能体授权，默认拒绝。
- **凭证托管**：上游服务的凭证加密存储，不会发给客户端。
- **写操作确认**：执行写操作前，先由用户本人确认。
- **稳定可观测**：内置限流、熔断、负载均衡、响应脱敏、调用日志和监控指标。

网关是一个 Go 程序，只依赖 Postgres。

## 快速开始

需要 Go 1.27。首次运行会下载依赖和一个本机使用的 Postgres，共约110MB。

1. 下载代码并启动网关。终端会显示控制台的地址、用户名和密码。

   ```bash
   git clone https://github.com/kirklin/mcp-gateway.git
   cd mcp-gateway
   go run ./cmd/gateway dev
   ```

2. 将自带的示例订单服务添加到 Claude Code，并在浏览器中登录。

   ```bash
   claude mcp add --transport http orders http://localhost:8080/orders/mcp
   ```

   ```bash
   claude mcp login orders
   ```

3. 在 Claude Code 中输入「查询订单 A1002」，再输入「给这个订单退款5元」。退款是写操作，执行前会请你确认。

数据保存在 `.dev` 目录中，删除该目录即可重新开始。

## 文档

| 文档 | 内容 |
|---|---|
| [使用指南](docs/guide.md) | 接入上游服务、审核和发布工具、设置访问策略 |
| [接入客户端](docs/clients.md) | 连接 Claude Code 等客户端、注册智能体、使用命令行工具 `mgw` |
| [部署与运维](docs/operations.md) | Docker Compose 和 Kubernetes 部署、配置、备份、升级 |
| [设计](docs/design.md) | 架构、调用流程、安全机制和主要取舍 |
| [开发](docs/development.md) | 目录结构、测试、修改控制台、增加后端协议 |
| [限制与验证](docs/status.md) | 已知限制、验证范围和性能数据 |

## 许可证

[Apache-2.0](LICENSE)
