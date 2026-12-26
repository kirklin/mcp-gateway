# MCP Gateway

English | [简体中文](README.zh-CN.md)

Turn your existing HTTP and gRPC APIs into MCP tools that AI agents can use.

<picture>
  <source media="(max-width: 600px) and (prefers-color-scheme: dark)" srcset="docs/images/gateway-dark-phone.svg">
  <source media="(max-width: 600px)" srcset="docs/images/gateway-light-phone.svg">
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/gateway-dark.svg">
  <img src="docs/images/gateway-light.svg" width="100%" alt="An agent's call to deploy a service passes through authentication, authorization, rate limits, credentials and confirmation before it reaches the HTTP API. A call without permission is denied at authorization. Calls to MCP servers and gRPC services take the same path.">
</picture>

## Features

- **No backend changes**: Tools are generated from OpenAPI, Swagger or gRPC reflection. Existing MCP servers can be proxied too.
- **Review before release**: Tools go live only after a security scan and human review. Each MCP server is released separately and can be rolled back at any time.
- **Fine-grained access**: Company SSO, with access granted by user, role and agent. Everything is denied by default.
- **Managed credentials**: Upstream credentials are stored encrypted and never sent to clients.
- **Confirmed writes**: Users confirm write operations before they run.
- **Reliable and observable**: Rate limits, circuit breaking, load balancing, response redaction, call logs and metrics are built in.

The gateway is a single Go program that depends only on Postgres. The console and the documentation are in Chinese for now.

## Quick start

Requires Go 1.27. The first run downloads the dependencies and a local Postgres, about 110 MB in total.

1. Get the code and start the gateway. The terminal prints the console URL (控制台), username (用户名) and password (密码).

   ```bash
   git clone https://github.com/kirklin/mcp-gateway.git
   cd mcp-gateway
   go run ./cmd/gateway dev
   ```

2. Add the built-in demo order service to Claude Code, then log in from the browser.

   ```bash
   claude mcp add --transport http orders http://localhost:8080/orders/mcp
   ```

   ```bash
   claude mcp login orders
   ```

3. In Claude Code, enter "Look up order A1002", then "Refund 5 yuan on this order". A refund is a write operation, so you are asked to confirm it before it runs.

Data is stored in the `.dev` directory. Delete it to start over.

## Documentation

| Document (in Chinese) | Contents |
|---|---|
| [User guide](docs/guide.md) | Add upstream services, review and release tools, set access policies |
| [Connect clients](docs/clients.md) | Connect Claude Code and other clients, register agents, use the `mgw` command-line tool |
| [Deployment and operations](docs/operations.md) | Docker Compose and Kubernetes deployment, configuration, backups, upgrades |
| [Design](docs/design.md) | Architecture, call flow, security mechanisms and main trade-offs |
| [Development](docs/development.md) | Project layout, tests, console changes, adding backend protocols |
| [Limits and verification](docs/status.md) | Known limits, what has been verified, performance figures |

## License

[Apache-2.0](LICENSE)
