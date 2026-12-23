// 发布和回滚一个 MCP Server。MCP Server 的页面和「发布」页面都用这里。
import { useState } from "react"

import { Act, Bullets, Notice, Rw, Small, Tag } from "@/components/bits"
import { ask, done } from "@/components/dialogs"
import { Text } from "@/components/form"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { useMe } from "@/lib/me"
import type { Change, Group, Plan, Version } from "@/lib/types"
import { isOwner, type Kind } from "@/lib/words"

const kinds: Record<Change["kind"], [string, Kind]> = { added: ["新增", "good"], removed: ["移除", "bad"], changed: ["修改", "info"] }

export const ChangeList = ({ list }: { list: Change[] }) => (
  <ul className="flex flex-col gap-2.5">
    {list.map((c, i) => (
      <li key={i} className="flex flex-col gap-1">
        <span className="flex flex-wrap items-center gap-1.5">
          <Tag kind={kinds[c.kind][1]}>{kinds[c.kind][0]}</Tag>
          {c.tool ? <code className="break-all">{c.tool}</code> : "整个 MCP Server"}
          {c.write && <Rw write />}
        </span>
        {c.details.length > 0 && <Bullets items={c.details} className="text-xs text-muted-foreground" />}
      </li>
    ))}
  </ul>
)

export const publish = (g: { id: number; hash: string }, note: string) => call<{ number: number }>("POST", `/servers/${g.id}/publish`, { hash: g.hash, note })

export function useCanPublish() {
  const me = useMe()
  return (g: Pick<Group, "owners">) => me.can.admin || isOwner(me, g.owners)
}

// PlanView 列出一个 MCP Server 待发布的变更，能发布的人可以在这里发布。
export function PlanView({ g, plan, dirty }: { g: Group; plan: Plan; dirty?: boolean }) {
  const refresh = useRefresh()
  const can = useCanPublish()(g)
  const [note, setNote] = useState("")
  const run = async () => {
    try {
      const { number } = await publish({ id: g.id, hash: plan.hash }, note)
      done(`版本${number}已发布，几秒后生效`)
      setNote("")
    } finally {
      await refresh() // 失败多半是因为内容又变了，让人看到最新的
    }
  }
  return (
    <div className="flex flex-col gap-4">
      {plan.changes.length > 0 && <ChangeList list={plan.changes} />}
      {plan.left.length > 0 && (
        <Notice kind="warn">
          <span>{plan.left.length}个工具不包含在本次发布中：</span>
          <Bullets items={plan.left} />
        </Notice>
      )}
      {plan.problem && <Notice kind="bad">无法发布：{plan.problem}。</Notice>}
      {can && plan.foreign.length > 0 && <Notice kind="warn">工具{plan.foreign.map((n) => `"${n}"`).join("、")}所属的上游服务由他人负责，请联系管理员发布。</Notice>}
      {can ? (
        <div className="flex flex-wrap items-end gap-2">
          <Text label="备注" className="min-w-48 flex-1" value={note} set={setNote} placeholder="选填" />
          <Act disabled={!!plan.problem || plan.foreign.length > 0 || dirty} run={run}>
            发布
          </Act>
        </div>
      ) : (
        <Small>仅管理员和 MCP Server 负责人可以发布</Small>
      )}
    </div>
  )
}

export async function rollback(g: Group, v: Version) {
  const changes = await get<Change[]>(`/servers/${g.id}/versions/${v.number}/changes`)
  const yes = await ask({
    title: `回滚到版本${v.number}？`,
    text: g.live ? (changes.length ? "回滚后，线上版本将产生以下变更：" : "该版本与线上版本一致。") : "MCP Server 已下线。回滚后将重新上线，包含以下内容：",
    body: changes.length > 0 && <ChangeList list={changes} />,
    action: "回滚",
    submit: () => call("POST", `/servers/${g.id}/versions/${v.number}/activate`),
  })
  if (yes) done(`已回滚到版本${v.number}`)
  return !!yes
}

export async function offline(g: Group) {
  const yes = await ask({ title: `下线"${g.slug}"？`, text: "下线后，客户端将无法访问该 MCP Server。可随时回滚到历史版本。", action: "下线", danger: true, submit: () => call("POST", `/servers/${g.id}/offline`) })
  if (yes) done("已下线，几秒后生效")
  return !!yes
}
