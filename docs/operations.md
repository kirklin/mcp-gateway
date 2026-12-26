# 部署与运维

- [使用 Docker Compose 部署](#使用-docker-compose-部署)
- [使用 Kubernetes 部署](#使用-kubernetes-部署)
- [反向代理](#反向代理)
- [配置](#配置)
- [监控](#监控)
- [备份和升级](#备份和升级)
- [重置管理员密码](#重置管理员密码)
- [轮换主密钥](#轮换主密钥)
- [数据库不可用时的影响](#数据库不可用时的影响)

## 使用 Docker Compose 部署

适用于单台机器。需要准备：

- Docker。
- 一个已解析到该机器的域名，并开放80和443端口。HTTPS 证书会自动申请。

1. 复制配置文件，按其中的说明填写。

   ```bash
   cp .env.example .env
   ```

2. 启动。

   ```bash
   docker compose up -d --build
   ```

3. 访问 `https://<域名>`，使用用户名 `admin` 和 `ADMIN_PASSWORD` 中设置的密码登录。

## 使用 Kubernetes 部署

管理端和数据面分开部署，数据面根据负载自动扩容。

1. 准备一个 Postgres，编码为 UTF8。表结构由网关自动创建。

2. 构建并推送镜像。

   ```bash
   docker build -t registry.example.com/mcp-gateway:1.0.0 .
   ```

   ```bash
   docker push registry.example.com/mcp-gateway:1.0.0
   ```

3. 按 [kubernetes.yaml](../deploy/kubernetes.yaml) 开头的说明，替换域名和镜像地址，并创建 Secret。

4. 部署。

   ```bash
   kubectl apply -f deploy/kubernetes.yaml
   ```

需要自动发现集群中的服务时，再部署 [kubernetes-discovery.yaml](../deploy/kubernetes-discovery.yaml)。

## 反向代理

使用已有的反向代理时，需要满足以下要求：

- **使用 HTTPS。** 网关不处理证书。
- **读超时足够长。** 至少为最长的工具超时时间加20秒，默认配置下不低于50秒。
- **传递用户 IP。** 将 `IP_HEADER` 设置为代理写入用户 IP 的请求头，用于限制登录和注册的频率。
- **不对外开放9090端口。** 该端口提供监控指标和健康检查。

网关需要直接连接 Postgres。使用 PgBouncer 时，必须设置为会话模式，否则各副本无法及时收到配置变更。

## 配置

配置全部通过环境变量设置。以下为必填项：

| 环境变量 | 说明 |
|---|---|
| `DATABASE_URL` | Postgres 地址 |
| `BASE_URL` | 对外地址，例如 `https://mcp.example.com` |
| `GATEWAY_SECRETS` | 主密钥，用于加密数据库中的凭证。所有副本需要保持一致 |

使用以下命令查看全部配置：

```bash
go run ./cmd/gateway serve -h
```

### 企业 SSO

支持所有兼容 OIDC 的 IdP。

1. 在 IdP 中注册一个客户端，回调地址填写 `https://<域名>/login/callback`。
2. 设置 `OIDC_ISSUER`、`OIDC_CLIENT_ID` 和 `OIDC_CLIENT_SECRET`。
3. 通过 `OIDC_ROLE_MAP` 将用户组映射为角色，例如 `platform=admin,dev=viewer`。

未映射的用户组可以直接在访问策略中使用。

### 注册账号

未接入企业 SSO 时，用户可以在登录页注册账号，由管理员审核后才能登录。设置 `SIGNUP=false` 可以关闭注册。

接入企业 SSO 后，注册默认关闭，以免注册的用户名占用同名的 SSO 账号。

### 负载均衡和服务网格

上游服务的域名解析到多个地址时，网关会自动分配请求，并暂时移除连续出错的地址，不需要设置。

在 Kubernetes 中，普通的 Service 只有一个地址，由 Kubernetes 分配请求。需要由网关分配时，将其改为 headless Service（`clusterIP: None`）。

使用服务网格时，设置 `MESH_ADDR` 为 Sidecar 代理的地址，访问内部服务的请求都会经过该代理。代理通过请求头识别服务时，再设置 `MESH_HEADERS`，例如 `X-Service={host},X-Caller=mcp-gateway`。

## 监控

9090端口提供以下路径：

| 路径 | 用途 |
|---|---|
| `/metrics` | Prometheus 格式的指标 |
| `/healthz` | 存活检查 |
| `/readyz` | 就绪检查 |

告警规则见 [alerts.yaml](../deploy/alerts.yaml)。

## 备份和升级

**备份**：同时备份 Postgres 和 `GATEWAY_SECRETS`。主密钥丢失后，已保存的凭证无法恢复。

**升级**：先备份数据库，再更换镜像并重启，表结构会自动更新。升级后，旧版本无法使用更新后的数据库。需要退回旧版本时，只能恢复备份。

## 重置管理员密码

以下命令会生成新的密码。需要先设置 `DATABASE_URL` 和 `GATEWAY_SECRETS`。

```bash
go run ./cmd/gateway user -name admin
```

使用 Docker Compose 部署时：

```bash
docker compose exec gateway /gateway user -name admin
```

## 轮换主密钥

1. 使用 `gateway keygen` 生成新密钥，写在 `GATEWAY_SECRETS` 的最前面，用逗号与旧密钥分隔，然后重启全部副本。
2. 运行 `gateway rekey`，使用新密钥重新加密数据库中的内容。
3. 从 `GATEWAY_SECRETS` 中移除旧密钥，再次重启全部副本。

## 数据库不可用时的影响

| 功能 | 影响 |
|---|---|
| 1小时内使用过的令牌 | 可以继续使用 |
| 其他令牌 | 返回500，提示稍后重试，不要求重新登录 |
| 需要用户确认的操作 | 拒绝执行 |
| 需要用户单独授权的第三方服务 | 拒绝调用 |
| 控制台和登录 | 不可用 |
| 调用日志 | 写入标准错误，不会丢失 |
| 重启网关 | 设置了 `SNAPSHOT` 时，使用最近的快照启动，只接受企业 IdP 签发的 JWT |
