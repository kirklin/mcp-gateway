// 管理接口返回的内容。字段的意思见 Go 代码里同名的结构。

export type Option = { name: string; title: string; hint: string; bool: boolean }
export type Protocol = { id: string; title: string; urlHint: string; document: string; binary: boolean; options: Option[] }
export type Finder = { id: string; title: string; hint: string; urlHint: string; namespaces: boolean }
export type Mask = { types: string[]; fields: string[] | null }
export type User = { id: number; name: string; local: boolean; roles: string[] | null; claimRoles: string[] | null; disabled: boolean; pending: boolean; note: string; createdAt: string; lastLoginAt: string | null }

export type Me = {
  user: User
  can: { view: boolean; edit: boolean; admin: boolean }
  baseURL: string
  discover: string
  protocols: Protocol[]
  finders: Finder[]
  twoPerson: boolean
  company: boolean
  maskTypes: string[]
  mask: Mask
  callback: string
}

export type Overview = {
  counts: { sources: number; broken: number; found: number; pending: number; tools: number; policies: number; users: number; signUps: number; connections: number }
  servers: number
  live: number
  changed: string[]
  behind: boolean
  paused: string[]
}
export type Tally = { ok: number; other: number; failed: number }
export type Slot = { at: string; p95: number } & Tally
export type Trend = { slots: Slot[]; total: Slot; before?: Slot }
export type Ranked = { server?: string; tool?: string; user?: string; agent?: string; p95: number } & Tally
export type Stats = Trend & { tools: Ranked[]; servers: Ranked[]; callers: Ranked[]; clients: Ranked[] }

export type Source = {
  id: number
  name: string
  protocol: string
  url: string
  hasDocument: boolean
  options: Record<string, string>
  credentialId: number | null
  importUser: number | null
  owners: string[]
  everyMinutes: number
  nextCheckAt: string | null
  checkedAt: string | null
  changedAt: string | null
  failures: number
  error: string
  skipped: string[]
  auth: string[]
  createdBy: string
  createdAt: string
  tools: number
  pending: number
  foundIn: string
  missingSince: string | null
}
export type Preview = { tools: { name: string; key: string; description: string; write: boolean }[]; skipped: string[]; auth: string[] }

export type Discovery = {
  id: number
  name: string
  kind: string
  url: string
  namespaces: string[]
  credentialId: number | null
  oldUntil: string | null
  owners: string[]
  trustOwners: boolean
  useCredential: number | null
  auto: boolean
  grouped: boolean
  everyMinutes: number
  checkedAt: string | null
  failures: number
  error: string
  skipped: string[]
  createdBy: string
  createdAt: string
  found: number
  new: number
  missing: number
}
export type Found = {
  id: number
  discoveryId: number
  discovery: string
  name: string
  description: string
  protocol: string
  url: string
  options: Record<string, string>
  owners: string[]
  state: "new" | "added" | "ignored"
  sourceId: number | null
  source: string
  outdated: boolean
  error: string
  missingSince: string | null
  createdAt: string
}

export type Schema = boolean | {
  type?: string | string[]
  description?: string
  properties?: Record<string, Schema>
  required?: string[]
  items?: Schema
  enum?: unknown[]
  const?: unknown
  anyOf?: Schema[]
  oneOf?: Schema[]
  $ref?: string
  $defs?: Record<string, Schema>
}
export type Finding = { level: "block" | "warn"; where: string; text: string }
export type Revision = {
  id: number
  toolId: number
  origin: string
  sourceText: string
  description: string
  inputSchema: Schema
  fields: string[]
  writeGuess: boolean
  write: boolean
  host: string
  status: "pending" | "approved" | "rejected" | "superseded"
  findings: Finding[]
  edits: number
  editedBy: string
  createdAt: string
  reviewedBy: string | null
  reviewedAt: string | null
  reviewNote: string
}
export type Tool = {
  id: number
  sourceId: number
  source: string
  protocol: string
  key: string
  name: string
  description: string
  write: boolean
  live: boolean
  pending: boolean
  removedAt: string | null
  servers: string[]
}
export type ToolDetail = Tool & { owners: string[]; current: Revision | null; next: Revision | null; changes: string[]; history: Revision[] }

export type Group = {
  id: number
  slug: string
  title: string
  instructions: string
  owners: string[]
  follows: number | null
  createdBy: string
  createdAt: string
  tools: number
  versions: number
  live: number
  liveBy: string | null
  liveAt: string | null
  changed: boolean
}
export type Setting = {
  toolId: number
  alias: string
  description: string
  fixed: Record<string, unknown>
  confirm: string
  projection: boolean
  mask: Mask | null
  ratePerMin: number
  timeoutMs: number
}
export type GroupItem = Setting & {
  name: string
  source: string
  protocol: string
  write: boolean
  live: boolean
  pending: boolean
  removed: boolean
  original: string
  parameters: Schema | null
}
export type GroupDetail = Group & { items: GroupItem[] }
export type Change = { tool: string; kind: "added" | "removed" | "changed"; write: boolean; details: string[] }
export type Plan = { hash: string; changes: Change[]; left: string[]; problem: string; foreign: string[] }
export type Unpublished = Group & Plan
export type Version = { number: number; note: string; createdBy: string; createdAt: string; tools: number; live: boolean }
export type Rollout = { id: number; at: string; serverId: number | null; server: string; action: "publish" | "rollback" | "offline"; number: number | null; note: string; actor: string }

export type Policy = { id: number; subject: string; agent: string; server: string; tool: string; access: "all" | "read" | "write"; effect: "allow" | "deny"; note: string; createdBy: string; createdAt: string }
export type Verdict = { server: string; tool: string; write: boolean; allowed: boolean; rule: number | null }
export type Credential = { id: number; name: string; kind: string; hosts: string[]; settings: Record<string, unknown>; hasSecret: boolean; updatedBy: string; updatedAt: string }
export type Agent = {
  id: string
  title: string
  owners: string[]
  hasSecret: boolean
  oldUntil: string | null
  issuer: string
  subject: string
  audiences: string[]
  redirectUris: string[]
  disabled: boolean
  usedAt: string | null
  createdBy: string
  createdAt: string
}

export type Call = { id: number; at: string; user: string; agent: string; via: string[]; server: string; tool: string; write: boolean; outcome: string; detail: string; ms: number; version: number | null; trace: string }
export type Log = { id: number; at: string; actor: string; action: string; target: string; detail: Record<string, unknown> | null }

export type MyGroup = { slug: string; url: string; tools: { name: string; description: string; write: boolean }[] }
export type Token = { id: number; kind: string; name: string; clientId: string | null; resource: string | null; servers: string[] | null; expiresAt: string; usedAt: string | null; createdAt: string }
export type Connection = { id: number; name: string; hosts: string[]; connectedAt: string | null }
export type Mine = { servers: MyGroup[]; tokens: Token[]; connections: Connection[] }
