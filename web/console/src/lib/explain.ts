// 审计日志里存的是接口的字段名，这里换成界面上的叫法。
import type { Log, Me, Policy } from "./types.ts"
import { credentialKinds, everyText, finderName, ownerNames, protocolName, roleNames, ruleText } from "./words.ts"

export type Fact = [name: string, value: string | string[]]

const yes = (v: unknown) => (v ? "是" : "否")
const join = (v: unknown) => (Array.isArray(v) ? v.join("、") : "")
const string = (name: string) => (v: unknown): Fact => [name, String(v ?? "")]

// 返回空的不显示，没列出来的照原样显示。
const facts: Record<string, (v: any, me: Me) => Fact | null> = {
  protocol: (v, me) => ["协议类型", protocolName(me, v)],
  url: string("地址"),
  namespaces: (v) => ["命名空间", join(v)],
  credential: (v) => ["凭证", v || "不使用"],
  everyMinutes: (v) => ["自动同步", everyText(v)],
  owners: (v) => ["负责人", ownerNames(v ?? [])],
  trustOwners: (v) => ["采用发现源声明的负责人", yes(v)],
  auto: (v) => ["自动添加", yes(v)],
  grouped: (v) => ["自动创建 MCP Server", yes(v)],
  title: string("描述"),
  instructions: string("使用说明（Instructions）"),
  follows: string("同步上游服务"),
  tools: (v) => ["工具", `${v}个`],
  description: string("工具描述"),
  write: (v) => ["类型", v ? "写操作" : "只读"],
  kind: (v, me) => ["类型", credentialKinds[v]?.[0] ?? finderName(me, v)],
  hosts: (v) => ["允许的目标主机", join(v)],
  name: string("请求头或参数名"),
  prefix: (v) => ["密钥前缀", String(v).trim()],
  audience: string("受众（Audience）"),
  authorizeUrl: string("授权端点"),
  tokenUrl: string("令牌端点"),
  revokeUrl: string("吊销端点"),
  issuer: string("签发方（Issuer）"),
  subject: string("主体（Subject）"),
  audiences: (v) => ["客户端 ID", join(v)],
  redirectUris: (v) => ["回调地址", join(v)],
  clientId: string("客户端 ID"),
  authStyle: string("客户端认证方式"),
  scopes: (v) => ["权限范围（Scope）", join(v)],
  resource: string("资源标识（Resource）"),
  internal: (v) => ["授权服务器部署在内网", yes(v)],
  checkIssuer: (v) => ["校验签发方", yes(v)],
  secretChanged: (v) => (v ? ["密钥", "已修改"] : null),
  roles: (v) => ["角色", roleNames(v)],
  disabled: (v) => ["状态", v ? "已停用" : "已启用"],
  days: (v) => ["有效期", `${v}天`],
  servers: (v) => ["MCP Server", join(v) || "全部"],
  values: (v) => ["重新加密", `${v}项`],
  changes: (v) => ["变更", v ?? []],
  left: (v) => ["未发布", v ?? []],
  note: string("备注"),
  revision: () => null,
}

export function explain(log: Log, me: Me): Fact[] {
  const { settings, options, ...rest } = (log.detail ?? {}) as Record<string, any>
  const d: Record<string, any> = { ...rest, ...options, ...settings }
  let out: (Fact | null)[]
  if (d.effect) {
    out = [["策略", ruleText(d as Policy)], ["备注", d.note ?? ""]]
  } else {
    const known = me.protocols.flatMap((p) => p.options)
    out = [...Object.keys(facts).filter((k) => k in d), ...Object.keys(d).filter((k) => !(k in facts))].map((k) => {
      const o = known.find((o) => o.name === k)
      if (o) return [o.title, o.bool ? yes(d[k] === "true") : String(d[k])]
      return facts[k] ? facts[k](d[k], me) : [k, JSON.stringify(d[k])]
    })
  }
  return out.filter((f): f is Fact => !!f && f[1].length > 0)
}
