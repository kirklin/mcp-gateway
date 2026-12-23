// 代号在界面上的叫法。同一个东西只在这里起一次名字。
import type { Group, Me, Policy, Rollout } from "./types.ts"

export type Kind = "plain" | "good" | "warn" | "bad" | "info"

const roles: Record<string, string> = { admin: "管理员", editor: "编辑者", viewer: "查看者" }
export const roleName = (r: string) => roles[r] || r
export const builtin = (r: string) => r in roles
export const roleNames = (list?: string[] | null) => (list?.length ? list.map(roleName).join("、") : "无")

// ownerName 是负责人给人看的写法。角色在库里写成 role:名称。
export const ownerName = (o: string) => (o.startsWith("role:") ? `角色"${o.slice(5)}"` : o)
export const ownerNames = (list: string[]) => list.map(ownerName).join("、")
export const isOwner = (me: Me, owners: string[]) => owners.includes(me.user.name) || [...(me.user.roles ?? []), ...(me.user.claimRoles ?? [])].some((r) => owners.includes("role:" + r))

// 标题里括号中的格式是给填表的人看的，列表里不用重复
export const protocolName = (me: Me, id: string) => me.protocols.find((p) => p.id === id)?.title.replace(/（.*）$/, "") || id
export const finderName = (me: Me, id: string) => me.finders.find((f) => f.id === id)?.title || id

export const every: [number, string][] = [[0, "关闭"], [15, "每15分钟"], [60, "每小时"], [360, "每6小时"], [1440, "每天"]]
export const spanText = (m: number) => (m % 1440 === 0 ? `${m / 1440}天` : m % 60 === 0 ? `${m / 60}小时` : `${m}分钟`)
export const everyText = (m: number) => every.find(([n]) => n === m)?.[1] ?? "每" + spanText(m)

export const effects: Record<Policy["effect"], string> = { allow: "允许", deny: "拒绝" }
export const scopes: Record<Policy["access"], string> = { all: "全部工具", read: "只读工具", write: "写操作工具" }
const who = (s: string) => (s === "*" ? "所有用户" : s.startsWith("user:") ? `"${s.slice(5)}"` : `角色"${roleName(s.slice(5))}"`)

type Rule = Pick<Policy, "subject" | "agent" | "server" | "tool" | "access" | "effect">

// ruleText 把一条规则写成一句话。
export function ruleText(p: Rule) {
  let by: string
  if (p.subject === "agent") by = `${p.agent === "@*" ? "所有已注册的智能体" : ` ${p.agent} `}以机器身份调用`
  else by = `${who(p.subject)}${p.agent === "*" ? "" : p.agent === "@*" ? "通过已注册的智能体" : `通过 ${p.agent} `}调用`
  const tool = p.tool === "*" ? scopes[p.access] : ` ${p.tool}${p.access === "all" ? "" : `（仅限${scopes[p.access]}）`}`
  return `${effects[p.effect]}${by}${p.server === "*" ? "全部 MCP Server " : ` ${p.server} `}中的${tool}`.trim()
}

// groupState 说明一个 MCP Server 现在在不在线上。
export function groupState(g: Pick<Group, "live" | "versions" | "changed">): [string, Kind][] {
  if (g.live) return [[`线上版本${g.live}`, "good"], ...(g.changed ? [["有变更待发布", "info"] as [string, Kind]] : [])]
  return [[g.versions ? "已下线" : "未发布", "plain"]]
}

export const actions: Record<Rollout["action"], string> = { publish: "发布", rollback: "回滚", offline: "下线" }
export const confirms: Record<string, string> = { "": "无需确认", client: "客户端确认（elicitation）", page: "网页确认" }
export const masks: Record<string, string> = { id: "身份证号", card: "银行卡号", secret: "密钥和令牌", phone: "手机号", email: "邮箱" }

export const outcomes: Record<string, [string, Kind]> = {
  ok: ["成功", "good"],
  tool_error: ["上游错误", "warn"],
  invalid: ["请求无效", "warn"],
  denied: ["无权限", "warn"],
  limited: ["已限流", "warn"],
  broken: ["已熔断", "bad"],
  asked: ["待用户处理", "info"],
  declined: ["用户已拒绝", "plain"],
  stale: ["确认已过期", "plain"],
  canceled: ["已取消", "plain"],
  failed: ["故障", "bad"],
}
// 有几种原因，网关记的是代号，换成人话。
export const reasons: Record<string, string> = { confirm: "操作确认", login: "第三方服务授权", upstream: "补充信息", "too large": "响应过大" }

export const credentialKinds: Record<string, [string, string]> = {
  header: ["API Key（请求头）", "通过请求头传递静态密钥，例如 Authorization: Bearer <token>。"],
  query: ["API Key（查询参数）", "通过 URL 查询参数传递静态密钥，例如 ?api_key=<key>。"],
  jwt: ["网关签发的 JWT", "包含用户和智能体身份，由上游服务通过 JWKS 验签。"],
  client: ["OAuth 2.0 客户端凭证", "Client Credentials 模式，由网关获取令牌，所有用户共用。"],
  user: ["OAuth 2.0 用户授权", "Authorization Code 模式，每个用户首次调用时单独授权，适用于 GitHub、Notion 等服务。"],
}
