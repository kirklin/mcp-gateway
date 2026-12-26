# 开发

- [目录结构](#目录结构)
- [测试](#测试)
- [修改控制台](#修改控制台)
- [增加后端协议](#增加后端协议)

## 目录结构

| 目录 | 内容 |
|---|---|
| [gateway](../gateway) | 核心：处理 MCP 请求。不依赖数据库和具体的后端协议 |
| [protocol](../protocol) | 后端协议：HTTP、gRPC、MCP，以及到上游服务的连接 |
| [control](../control) | 上游服务、审核、MCP Server、发布 |
| [discovery](../discovery) | 发现源：Kubernetes、服务目录 |
| [identity](../identity) | 用户、智能体、登录、令牌、访问策略 |
| [credential](../credential) | 上游服务的凭证 |
| [confirm](../confirm) | 网页确认 |
| [limit](../limit) | 限流 |
| [store](../store) | 数据库、表结构、加密 |
| [web](../web) | 管理接口、登录和确认页面。控制台在 [web/console](../web/console) |
| [cmd/gateway](../cmd/gateway) | 网关的入口：配置、启动、监控、本机试用 |
| [cmd/mgw](../cmd/mgw) | 命令行工具 |
| [internal](../internal) | 示例订单服务、测试使用的模拟 IdP |
| [deploy](../deploy) | 反向代理、Kubernetes 和告警的配置 |
| [docs/images](images) | README 的图片和生成图片的程序 |

## 测试

运行全部测试：

```bash
go test ./...
```

部分测试需要 Postgres。运行过一次 `go run ./cmd/gateway dev` 后，会自动使用已下载的 Postgres，也可以通过 `TEST_DATABASE_URL` 指定。两者都没有时，跳过这些测试。

以下测试默认不运行：

| 命令 | 用途 |
|---|---|
| `LIVE=1 go test -count=1 -run Live -v ./cmd/gateway` | 调用真实的公开服务，需要联网 |
| `SCALE=1 go test -count=1 -run Scale -v ./cmd/gateway` | 测试5000个工具时的性能 |
| `go test -run '^$' -bench Call ./cmd/gateway` | 测量网关增加的耗时 |

## 修改控制台

控制台使用 TanStack Start、shadcn（基于 UI SDK）和 Tailwind，需要 pnpm 和 Node 24。

编译后的文件已包含在代码库中，不修改控制台时，只需要 Go 就能编译网关。

1. 启动网关。

   ```bash
   go run ./cmd/gateway dev
   ```

2. 启动开发服务器，访问 `http://localhost:3000/console/`，修改后立即生效。

   ```bash
   cd web/console && pnpm install && pnpm dev
   ```

3. 修改完成后重新编译，将 `dist` 中的文件一起提交。遗漏时，`go test ./web` 会失败。

   ```bash
   cd web/console && pnpm build
   ```

界面文案遵循[文案规范](copy-guide.md)。

## 增加后端协议

实现 `gateway.Importer` 和 `gateway.Invoker` 两个接口，再到 [cmd/gateway/protocols.go](../cmd/gateway/protocols.go) 中注册，步骤见[协议扩展](design.md#协议扩展)。
