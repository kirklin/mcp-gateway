# 接入客户端

本文介绍如何让 MCP 客户端、自研的智能体和命令行连接网关。

- [端点](#端点)
- [认证方式](#认证方式)
- [连接 MCP 客户端](#连接-mcp-客户端)
- [注册智能体](#注册智能体)
- [命令行工具 mgw](#命令行工具-mgw)

示例中的 `https://mcp.example.com` 为网关地址，`orders` 为 MCP Server 的名称。

## 端点

| 端点 | 提供的工具 |
|---|---|
| `https://mcp.example.com/orders/mcp` | 该 MCP Server 中用户有权限使用的全部工具 |
| `https://mcp.example.com/all/mcp` | 检索工具、查看参数、调用工具三个固定的工具 |

工具较多时，使用 `/all/mcp`。模型先按用途检索，再调用需要的工具，不会一次加载全部定义。

## 认证方式

| 方式 | 适用场景 | 使用方法 |
|---|---|---|
| 浏览器登录（OAuth） | Claude Code 等支持 OAuth 的客户端 | 填写端点，按提示在浏览器中登录 |
| 个人访问令牌 | 脚本，或不支持 OAuth 的客户端 | 在「个人中心」中创建，通过请求头 `Authorization: Bearer <令牌>` 传递 |
| 已注册的智能体 | 自研的智能体，包括没有用户参与的后台任务 | 见[注册智能体](#注册智能体) |
| 企业 IdP 签发的 JWT | 已持有企业令牌的客户端 | 由管理员设置 `OIDC_AUDIENCE`，网关直接校验 |

浏览器登录后，访问令牌的有效期为1小时，会自动续期。每30天需要重新登录一次。

## 连接 MCP 客户端

### Claude Code

```bash
claude mcp add --transport http orders https://mcp.example.com/orders/mcp
```

```bash
claude mcp login orders
```

旧版本没有 `login` 命令时，在 Claude Code 中输入 `/mcp`，选择 orders 后登录。

### 其他客户端

大多数客户端使用以下格式的配置。每个 MCP Server 的命令和配置也可以在控制台的详情页中复制。

```json
{
  "mcpServers": {
    "orders": {
      "type": "http",
      "url": "https://mcp.example.com/orders/mcp"
    }
  }
}
```

## 注册智能体

未注册的客户端，名称由其自行声明，网关无法核实。智能体在控制台的「智能体」中注册后，每次调用都要认证身份，在访问策略和日志中显示为 `@名称`。

### 选择身份凭据

| 凭据 | 说明 |
|---|---|
| 密钥 | 注册后生成，只显示一次 |
| 运行环境签发的令牌 | Kubernetes 的 ServiceAccount 令牌或 SPIFFE 的 JWT。智能体不需要保管密钥，建议优先使用 |

使用运行环境签发的令牌时，需要满足以下条件：

- 注册时填写令牌的签发方（`iss`）和主体（`sub`）。
- 令牌的受众（`aud`）为网关地址。
- 网关能够访问签发方的公钥。使用 SPIRE 时，需要设置 `jwt_issuer`。

### 以机器身份调用

适用于定时任务等没有用户参与的场景。智能体先换取访问令牌：

```bash
curl https://mcp.example.com/oauth/token \
  -u "report-bot:$SECRET" \
  -d grant_type=client_credentials \
  -d resource=https://mcp.example.com/orders/mcp
```

令牌的有效期为5分钟，只能用于 `resource` 指定的 MCP Server。

机器身份需要单独授权。创建访问策略时，主体选择「智能体（机器身份）」。「所有用户」不包含机器身份。

### 代表用户调用

智能体收到用户的令牌后，通过 Token Exchange（RFC 8693）换取自己的令牌，用户身份会保留在新令牌中：

```bash
curl https://mcp.example.com/oauth/token \
  -u "report-bot:$SECRET" \
  -d grant_type=urn:ietf:params:oauth:grant-type:token-exchange \
  -d subject_token_type=urn:ietf:params:oauth:token-type:access_token \
  --data-urlencode subject_token="$RECEIVED" \
  -d resource=https://mcp.example.com/orders/mcp
```

`$RECEIVED` 为收到的令牌。

### 委托给其他智能体

使用同样的方式换取令牌，将 `resource` 设置为目标智能体的地址 `https://mcp.example.com/agents/<名称>`，再将换取的令牌传递给目标智能体。

调用日志会记录发起的用户和完整的委托链。停用其中任何一个智能体后，经过它的委托立即失效。

各种凭据对应的完整命令，可以在智能体的详情页中复制。

## 命令行工具 mgw

编程智能体可以通过 `mgw` 命令使用工具，不需要连接 MCP。工具定义不占用上下文；超过4KB的响应会保存为文件，只输出路径和结构。

安装：

```bash
go install ./cmd/mgw
```

登录：

```bash
mgw login https://mcp.example.com
```

查找并调用工具：

```bash
mgw search 退款
```

```bash
mgw show orders/refundOrder
```

```bash
mgw call orders/refundOrder id=A1002 body.amountCents=500
```

写操作需要确认时，命令输出一个链接，退出码为4。用户在网页中允许后，使用相同的参数再次运行即可执行。

将使用说明写入 `AGENTS.md`，智能体即可自行使用：

```bash
mgw guide >> AGENTS.md
```

在 CI 等无法打开浏览器的环境中，通过环境变量 `MGW_URL` 和 `MGW_TOKEN` 指定网关地址和访问令牌。

| 退出码 | 含义 |
|---|---|
| 0 | 成功 |
| 1 | 工具返回错误，或其他错误 |
| 2 | 命令或参数错误 |
| 3 | 未登录，或登录已失效 |
| 4 | 需要用户在浏览器中确认或授权，操作未执行 |
| 5 | 网关不可用 |

全部命令和参数见 `mgw -h`。
