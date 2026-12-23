import { Link, createFileRoute } from "@tanstack/react-router"
import { ChevronRightIcon } from "lucide-react"
import { useState } from "react"
import { cn } from "cn"

import { Act, Bullets, Rw, Some, Tag } from "@/components/bits"
import { ask, done } from "@/components/dialogs"
import { Find } from "@/components/form"
import { Nothing, Page, Panel } from "@/components/page"
import { ReviewForm, risks, type Pending } from "@/components/review"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { count } from "@/lib/format"
import { need, useMe, words } from "@/lib/me"
import { isOwner } from "@/lib/words"

export const Route = createFileRoute("/_app/review")({
  beforeLoad: need("view"),
  validateSearch: words("source"),
  loader: () => get<Pending[]>("/review"),
  component: Review,
})

function Review() {
  const me = useMe()
  const all = Route.useLoaderData()
  const { source } = Route.useSearch()
  const navigate = Route.useNavigate()
  const refresh = useRefresh()
  const [open, setOpen] = useState<number | null>(null)
  const [picked, setPicked] = useState(new Set<number>())
  const sources = [...new Map(all.map((d) => [d.sourceId, d.source]))]
  const list = all.filter((d) => !source || String(d.sourceId) === source)
  const can = (d: Pending) => me.can.admin || isOwner(me, d.owners)
  const easy = list.filter((d) => can(d) && !d.next.write && d.next.description && !d.next.findings.length)
  const chosen = list.filter((d) => picked.has(d.next.id))
  const pick = (id: number, on: boolean) =>
    setPicked((old) => {
      const s = new Set(old)
      if (on) s.add(id)
      else s.delete(id)
      return s
    })
  const approve = async () => {
    const { failed } = await call<{ failed: { revision: number; error: string }[] }>("POST", "/review", chosen.map((d) => ({ revision: d.next.id, edits: d.next.edits, approve: true })))
    setPicked(new Set())
    await refresh()
    if (failed.length) await ask({ title: `已通过${chosen.length - failed.length}个，${failed.length}个操作失败`, body: <Bullets items={failed.map((f) => f.error + "。")} />, action: null })
    else done(`已通过${chosen.length}个工具，发布后生效`)
  }
  return (
    <Page title="工具审核" text="新增或变更的工具，审核通过后才能发布。审核期间，线上版本不受影响。">
      {all.length ? (
        <>
          <div className="flex min-h-7 flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <Find
                label="上游服务"
                className="w-64"
                none={`全部上游服务（${all.length}）`}
                value={source ?? null}
                set={(id) => {
                  navigate({ search: id ? { source: id } : {}, replace: true })
                  setPicked(new Set())
                }}
                options={sources.map(([id, name]) => [String(id), `${name}（${all.filter((d) => d.sourceId === id).length}）`])}
              />
              {easy.length > 0 && (
                <Button variant="ghost" onClick={() => setPicked(new Set(easy.map((d) => d.next.id)))}>
                  选择{count(easy.length)}个只读且无警告的工具
                </Button>
              )}
            </div>
            {chosen.length > 0 && (
              <div className="flex items-center gap-2">
                <Button variant="ghost" onClick={() => setPicked(new Set())}>
                  取消选择
                </Button>
                <Act run={approve}>通过（{chosen.length}）</Act>
              </div>
            )}
          </div>
          <Panel>
            {list.length ? (
              <Some key={source} rows={list}>
                {(rows) => (
                  <ul className="divide-y">
                    {rows.map((d) => (
                      <Item key={d.next.id} d={d} can={can(d)} open={open === d.id} toggle={() => setOpen(open === d.id ? null : d.id)} picked={picked.has(d.next.id)} pick={(on) => pick(d.next.id, on)} done={refresh} />
                    ))}
                  </ul>
                )}
              </Some>
            ) : (
              <Nothing>该上游服务暂无待审核的工具</Nothing>
            )}
          </Panel>
        </>
      ) : (
        <Panel>
          <Nothing action={<Button variant="outline" render={<Link to="/releases" />}>前往发布</Button>}>暂无待审核的工具</Nothing>
        </Panel>
      )}
    </Page>
  )
}

function Item({ d, can, open, toggle, picked, pick, done }: { d: Pending; can: boolean; open: boolean; toggle: () => void; picked: boolean; pick: (on: boolean) => void; done: () => Promise<unknown> }) {
  const r = d.next
  const bad = risks(r).length
  const warn = r.findings.length - bad
  return (
    <li>
      <div className="flex min-h-11 items-center gap-3 py-1.5 pr-4 pl-3 hover:bg-muted/50">
        {can ? <Checkbox aria-label={"选择 " + d.name} checked={picked} onCheckedChange={(v) => pick(v === true)} /> : <span className="w-4" />}
        <button type="button" aria-expanded={open} aria-label={`${open ? "收起" : "展开"} ${d.name}`} onClick={toggle} className="flex min-w-0 flex-1 items-center gap-3 self-stretch rounded-md text-left outline-none focus-visible:ring-3 focus-visible:ring-ring/35">
          <span className="flex min-w-0 flex-1 items-center gap-1.5 sm:flex-none sm:basis-2/5 lg:basis-1/4">
            <code className="truncate font-medium" title={d.name}>
              {d.name}
            </code>
            {r.write && <Rw write />}
          </span>
          <span className={cn("hidden min-w-0 flex-1 truncate sm:block", !r.description && "text-muted-foreground")} title={r.description}>
            {r.description || "暂无描述"}
          </span>
          <span className="hidden w-28 shrink-0 truncate text-muted-foreground lg:block" title={`${d.source} · ${d.key}`}>
            {d.source}
          </span>
          <span className="flex shrink-0 items-center justify-end gap-1.5 md:w-44">
            {bad > 0 && <Tag kind="bad">{bad}项高风险</Tag>}
            {warn > 0 && <Tag kind="warn">{warn}项警告</Tag>}
            {d.current ? <Tag kind="info">{d.changes.length ? `${d.changes.length}处变更` : "变更"}</Tag> : <Tag>新增</Tag>}
          </span>
          <ChevronRightIcon className={cn("size-4 shrink-0 text-muted-foreground transition-transform", open && "rotate-90")} aria-hidden="true" />
        </button>
      </div>
      {open && (
        <div className="border-t bg-muted/30 p-3 sm:pl-11 [&>*]:max-w-3xl">
          <ReviewForm d={d} can={can} done={done} />
        </div>
      )}
    </li>
  )
}
