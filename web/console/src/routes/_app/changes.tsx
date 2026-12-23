import { createFileRoute } from "@tanstack/react-router"
import { RefreshCwIcon } from "lucide-react"
import { useState } from "react"

import { Act, Bullets, Cell, Facts, Grid, Muted, Row, Time } from "@/components/bits"
import { More } from "@/components/more"
import { Loading, Nothing, Page, Panel } from "@/components/page"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { usePages } from "@/lib/data"
import { explain } from "@/lib/explain"
import { need, useMe } from "@/lib/me"
import type { Log } from "@/lib/types"

export const Route = createFileRoute("/_app/changes")({
  beforeLoad: need("view"),
  component: Changes,
})

function Changes() {
  const me = useMe()
  const p = usePages<Log>("/changes")
  const [open, setOpen] = useState<Log | null>(null)
  return (
    <Page
      title="审计日志"
      text="记录全部配置变更，仅可查看。"
      actions={
        <Act variant="outline" size="icon" aria-label="刷新" title="刷新" disabled={p.busy} run={p.reload}>
          <RefreshCwIcon />
        </Act>
      }
    >
      <Panel>
        {!p.rows ? (
          <Loading />
        ) : p.rows.length ? (
          <Grid head={["时间", "用户@sm", "操作", "对象", "详情@md"]}>
            {p.rows.map((c) => {
              const short = explain(c, me)
                .map(([name, v]) => `${name}：${typeof v === "string" ? v : v.join("；")}`)
                .join("，")
              return (
                <Row key={c.id} className="cursor-default" onClick={() => setOpen(c)}>
                  <Cell className="text-muted-foreground">
                    <Time at={c.at} exact />
                  </Cell>
                  <Cell from="sm">{c.actor}</Cell>
                  <Cell>
                    <button type="button" className="rounded-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/35" aria-label={`查看${c.action} ${c.target} 的详情`}>
                      {c.action}
                    </button>
                  </Cell>
                  <Cell className="text-strong" title={c.target}>{c.target || <Muted />}</Cell>
                  <Cell fill from="md" className="text-muted-foreground" title={short}>{short || "—"}</Cell>
                </Row>
              )
            })}
          </Grid>
        ) : (
          <Nothing>暂无审计日志</Nothing>
        )}
        <More p={p} />
      </Panel>
      <Detail log={open} close={() => setOpen(null)} />
    </Page>
  )
}

function Detail({ log: now, close }: { log: Log | null; close: () => void }) {
  const me = useMe()
  const [log, setLog] = useState(now)
  if (now && now !== log) setLog(now)
  const facts = log ? explain(log, me) : []
  return (
    <Sheet open={!!now} onOpenChange={(v) => !v && close()}>
      <SheetContent className="gap-0 overflow-y-auto data-[side=right]:w-full data-[side=right]:sm:max-w-md">
        {log && (
          <>
            <SheetHeader className="gap-1.5 border-b p-4 pr-12">
              <SheetTitle className="text-sm font-semibold break-all">
                {log.action} {log.target}
              </SheetTitle>
              <SheetDescription className="flex flex-wrap gap-x-3">
                <span className="text-foreground">{log.actor}</span>
                <Time at={log.at} exact />
              </SheetDescription>
            </SheetHeader>
            <div className="p-4">{facts.length ? <Facts one className="[&_dt]:w-28" list={facts.map(([name, v]) => [name, typeof v === "string" ? v : <Bullets items={v} />])} /> : <p className="text-muted-foreground">没有更多详情</p>}</div>
          </>
        )}
      </SheetContent>
    </Sheet>
  )
}
