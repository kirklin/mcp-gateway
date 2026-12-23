import { Link, createFileRoute } from "@tanstack/react-router"
import { useState } from "react"

import { Act, Bullets, Cell, Grid, Muted, Notice, Row, Tag, Tags, Time } from "@/components/bits"
import { ask, done } from "@/components/dialogs"
import { More } from "@/components/more"
import { Nothing, Page, Panel } from "@/components/page"
import { PlanView, publish, useCanPublish } from "@/components/release"
import { Button } from "@/components/ui/button"
import { get } from "@/lib/api"
import { usePages, useRefresh } from "@/lib/data"
import { need } from "@/lib/me"
import { useOverview } from "@/lib/overview"
import type { Rollout, Unpublished } from "@/lib/types"
import { actions, groupState } from "@/lib/words"

export const Route = createFileRoute("/_app/releases")({
  beforeLoad: need("view"),
  loader: () => get<Unpublished[]>("/unpublished"),
  component: Releases,
})

function Releases() {
  const list = Route.useLoaderData()
  const refresh = useRefresh()
  const can = useCanPublish()
  const [open, setOpen] = useState<number | null>(list.length === 1 ? list[0].id : null)
  const log = usePages<Rollout>("/rollouts")
  const pending = useOverview().data?.counts.pending ?? 0
  const ready = list.filter((g) => can(g) && !g.problem && !g.foreign.length)
  const all = async () => {
    const failed: string[] = []
    const yes = await ask({
      title: `发布${ready.length}个 MCP Server？`,
      text: ready.map((g) => g.slug).join("、"),
      fields: [{ name: "note", label: "备注", placeholder: "选填" }],
      action: "发布",
      submit: async ({ note }) => {
        for (const g of ready) {
          try {
            await publish(g, note)
          } catch (err) {
            failed.push(`${g.slug}：${(err as Error).message}`)
          }
        }
      },
    })
    if (!yes) return
    await Promise.all([refresh(), log.reload()])
    if (failed.length) await ask({ title: `已发布${ready.length - failed.length}个，${failed.length}个发布失败`, body: <Bullets items={failed} />, action: null })
    else done(`已发布${ready.length}个 MCP Server，几秒后生效`)
  }
  return (
    <Page title="发布管理" text="工具和 MCP Server 的变更在发布后生效，各 MCP Server 独立发布。访问策略和凭证的修改立即生效，无需发布。" actions={ready.length > 1 && <Act run={all}>全部发布（{ready.length}）</Act>}>
      {pending > 0 && (
        <Notice>
          <span>
            还有{pending}个工具待审核，通过后才能发布。
            <Link to="/review" className="link">
              前往审核
            </Link>
          </span>
        </Notice>
      )}
      <Panel title={list.length > 0 && `待发布（${list.length}）`}>
        {list.length ? (
          <ul className="divide-y">
            {list.map((g) => (
              <li key={g.id}>
                <div className="flex min-h-11 items-center gap-3 py-1.5 pr-3 pl-3 hover:bg-muted/50">
                  <span className="flex min-w-0 flex-1 items-center gap-3 sm:flex-none sm:basis-2/5 lg:basis-1/4">
                    <Link to="/servers/$id" params={{ id: String(g.id) }} className="truncate name" title={g.slug}>
                      {g.slug}
                    </Link>
                    <Tags list={groupState({ ...g, changed: false })} />
                  </span>
                  <span className="hidden min-w-0 flex-1 truncate text-muted-foreground sm:block" title={g.title}>
                    {g.title}
                  </span>
                  {g.problem && <Tag kind="bad">无法发布</Tag>}
                  <span className="hidden text-xs whitespace-nowrap text-muted-foreground md:block">
                    {g.changes.length}处变更
                    {g.left.length > 0 && `，${g.left.length}个工具不会发布`}
                  </span>
                  <Button size="sm" variant="outline" aria-expanded={open === g.id} onClick={() => setOpen(open === g.id ? null : g.id)}>
                    {open === g.id ? "收起" : "查看"}
                  </Button>
                </div>
                {open === g.id && (
                  <div className="border-t bg-muted/30 p-3 [&>*]:max-w-3xl">
                    <PlanView key={g.hash} g={g} plan={g} />
                  </div>
                )}
              </li>
            ))}
          </ul>
        ) : (
          <Nothing>暂无待发布的变更</Nothing>
        )}
      </Panel>
      {!!log.rows?.length && (
        <Panel title="发布历史">
          <Grid head={["时间", "MCP Server", "操作", "备注@md", "操作人@sm"]}>
            {log.rows.map((r) => (
              <Row key={r.id}>
                <Cell className="text-muted-foreground">
                  <Time at={r.at} exact />
                </Cell>
                <Cell title={r.server}>
                  {r.serverId ? (
                    <Link to="/servers/$id" params={{ id: String(r.serverId) }} search={{ tab: "versions" }} className="name">
                      {r.server}
                    </Link>
                  ) : (
                    <Muted>{r.server}（已删除）</Muted>
                  )}
                </Cell>
                <Cell>{r.action === "rollback" ? `回滚到版本${r.number}` : `${actions[r.action]}${r.number ? `版本${r.number}` : ""}`}</Cell>
                <Cell fill from="md" className="text-muted-foreground" title={r.note}>{r.note || "—"}</Cell>
                <Cell from="sm">{r.actor}</Cell>
              </Row>
            ))}
          </Grid>
          <More p={log} />
        </Panel>
      )}
    </Page>
  )
}
