import { Link, createFileRoute } from "@tanstack/react-router"
import { RefreshCwIcon } from "lucide-react"
import { useState } from "react"

import { Act, Cell, Code, Facts, Grid, Muted, Row, Rw, Tag, Time } from "@/components/bits"
import { Filter, Pick, Range, type Choice } from "@/components/form"
import { More } from "@/components/more"
import { Loading, Nothing, Page, Panel } from "@/components/page"
import { Legend, Trend } from "@/components/trend"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { metrics, ms, spanOf, spans, total } from "@/lib/chart"
import { usePages } from "@/lib/data"
import { count } from "@/lib/format"
import { useMe, words } from "@/lib/me"
import { useStats } from "@/lib/stats"
import type { Call, Trend as Data } from "@/lib/types"
import { outcomes, reasons } from "@/lib/words"

const names = ["outcome", "user", "agent", "server", "tool"] as const
type Search = Partial<Record<(typeof names)[number], string>>

export const Route = createFileRoute("/_app/calls")({
  validateSearch: words(...names, "span"),
  component: Calls,
})

const results: Choice[] = [
  ["", "全部"],
  ["failed,broken", "仅看故障"],
  ["tool_error,invalid,denied,limited,broken,declined,stale,canceled,failed", "仅看未成功"],
  ...Object.entries(outcomes).map(([k, [name]]): Choice => [k, name]),
]

type Since = "day" | "week" | "month" | "all"
const ranges: [Since, string, string?][] = [...spans, ["all", "全部时间"]]

function Calls() {
  const me = useMe()
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
  const range: Since = search.span === "all" ? "all" : search.span ? spanOf(search.span) : "week"
  const f = Object.fromEntries(names.map((n) => [n, search[n] ?? ""])) as Record<(typeof names)[number], string>
  const query = new URLSearchParams(names.filter((n) => f[n]).map((n) => [n, f[n]])).toString()
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
  const p = usePages<Call>(`/calls?${query}${range === "all" ? "" : `&span=${range}&zone=${encodeURIComponent(zone)}`}`)
  const [turn, setTurn] = useState(0)
  const trend = useStats<Data>(range === "all" ? "" : `/calls/trend?span=${range}&${query}`, turn)
  const [open, setOpen] = useState<Call | null>(null)
  const go = (next: Search & { span?: string }) => navigate({ search: (old) => Object.fromEntries(Object.entries({ ...old, ...next }).filter(([, v]) => v)), replace: true })
  const field = (k: (typeof names)[number], name: string) => <Filter name={name} className="w-full sm:w-44" value={f[k]} set={(v) => go({ [k]: v })} />
  return (
    <Page
      title="调用日志"
      text={me.can.view ? "全部用户和智能体的工具调用日志，不记录请求参数和响应内容。" : "你的工具调用日志，不记录请求参数和响应内容。"}
      range={
        <>
          <Range value={range} options={ranges} set={(span) => go({ span })} />
          <Act
            variant="outline"
            size="icon"
            aria-label="刷新"
            title="刷新"
            disabled={p.busy}
            run={() => {
              setTurn(turn + 1)
              return p.reload()
            }}
          >
            <RefreshCwIcon />
          </Act>
        </>
      }
    >
      <div className="grid grid-cols-2 items-center gap-2 sm:flex sm:flex-wrap" role="search">
        <Pick name="结果" className="w-full sm:w-44" value={f.outcome} set={(outcome) => go({ outcome })} options={results} />
        {me.can.view && field("user", "用户")}
        {field("agent", "客户端")}
        {field("server", "MCP Server")}
        {field("tool", "工具")}
        {query && (
          <Button variant="ghost" className="text-muted-foreground" onClick={() => go(Object.fromEntries(names.map((n) => [n, ""])))}>
            清除筛选
          </Button>
        )}
      </div>
      {trend.data && range !== "all" && total(trend.data.total) > 0 && (
        <Panel pad>
          <div className="flex flex-col gap-2">
            <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
              <Summary data={trend.data} picked={!!f.outcome} />
              <Legend />
            </div>
            <Trend slots={trend.data.slots} span={trend.stale ? spanOf(range) : range} height={112} />
          </div>
        </Panel>
      )}
      <Panel>
        {!p.rows ? (
          <Loading />
        ) : p.rows.length ? (
          <Grid className="[&_td]:h-9" head={["时间", "工具", "MCP Server@md", "调用方@sm", "客户端@xl", "结果", "#耗时@sm"]}>
            {p.rows.map((c) => (
              <Row key={c.id} className="cursor-default" onClick={() => setOpen(c)}>
                <Cell className="text-muted-foreground">
                  <Time at={c.at} exact />
                </Cell>
                <Cell fill title={c.tool}>
                  <button type="button" className="inline-flex max-w-full items-center gap-2 rounded-xs align-middle outline-none focus-visible:ring-3 focus-visible:ring-ring/35" aria-label={`查看 ${c.tool} 的调用详情`}>
                    <code className="truncate text-strong">{c.tool}</code>
                    {c.write && (
                      <span className="hidden sm:inline">
                        <Tag>写操作</Tag>
                      </span>
                    )}
                  </button>
                </Cell>
                <Cell from="md" className="font-mono text-[0.92em]">{c.server || <Muted />}</Cell>
                <Cell from="sm" className="max-w-44">{c.user || <Muted>机器身份</Muted>}</Cell>
                <Cell from="xl" title={chain(c)}>{chain(c) || <Muted />}</Cell>
                <Cell title={why(c)}>
                  <Result c={c} />
                </Cell>
                <Cell num from="sm">{ms(c.ms)}</Cell>
              </Row>
            ))}
          </Grid>
        ) : (
          <Nothing>{query ? "没有符合条件的日志" : range === "all" ? "暂无调用日志" : `${ranges.find(([r]) => r === range)![1]}暂无调用日志`}</Nothing>
        )}
        <More p={p} />
      </Panel>
      <Detail c={open} close={() => setOpen(null)} go={go} />
    </Page>
  )
}

const chain = (c: Call) => [...c.via, c.agent].filter(Boolean).join(" → ")
const why = (c: Call) => reasons[c.detail] || c.detail
// 大多数是成功的，只给没成功的加底色，一眼能看到。
const Result = ({ c }: { c: Call }) => (c.outcome === "ok" ? <Muted>{outcomes.ok[0]}</Muted> : <Tag kind={outcomes[c.outcome]?.[1]}>{outcomes[c.outcome]?.[0] ?? c.outcome}</Tag>)

// 已经按结果筛过，成功率和故障数就没有意义了。
function Summary({ data: { total: t }, picked }: { data: Data; picked: boolean }) {
  const rate = metrics.rate.of(t)
  const list: [string, string][] = [["调用", count(total(t))]]
  if (!picked) list.push(["成功率", rate == null ? "—" : metrics.rate.text(rate)], ["故障", count(t.failed)])
  list.push(["P95 耗时", ms(t.p95)])
  return (
    <p className="flex flex-wrap gap-x-4 text-xs text-muted-foreground">
      {list.map(([name, v]) => (
        <span key={name}>
          {name} <b className="font-medium text-strong tabular-nums">{v}</b>
        </span>
      ))}
    </p>
  )
}

function Detail({ c: now, close, go }: { c: Call | null; close: () => void; go: (s: Search) => void }) {
  const me = useMe()
  const [c, setC] = useState(now)
  if (now && now !== c) setC(now) // 收起的过程中，内容还要留着
  const filter = (s: Search) => {
    close()
    go(s)
  }
  return (
    <Sheet open={!!now} onOpenChange={(v) => !v && close()}>
      <SheetContent className="gap-0 overflow-y-auto data-[side=right]:w-full data-[side=right]:sm:max-w-md">
        {c && (
          <>
            <SheetHeader className="gap-1.5 border-b p-4 pr-12">
              <SheetTitle className="font-mono text-sm break-all">{c.tool}</SheetTitle>
              <SheetDescription className="flex flex-wrap items-center gap-x-3 gap-y-1 text-foreground">
                <Result c={c} />
                <span className="tabular-nums">{ms(c.ms)}</span>
                <span className="text-muted-foreground">
                  <Time at={c.at} exact />
                </span>
              </SheetDescription>
            </SheetHeader>
            <div className="flex flex-col gap-4 p-4">
              <Facts
                one
                list={[
                  ["原因", why(c)],
                  ["MCP Server", c.server && <code>{c.server}</code>],
                  ["版本", c.version],
                  ["类型", <Rw write={c.write} />],
                  ["调用方", c.user || "机器身份"],
                  ["客户端", chain(c)],
                  ["Trace ID", c.trace && <Code text={c.trace} />],
                  ["日志编号", String(c.id)],
                ]}
              />
              <div className="flex flex-wrap gap-2 border-t pt-4">
                <Button size="sm" variant="outline" onClick={() => filter({ server: c.server, tool: c.tool })}>
                  该工具的日志
                </Button>
                {me.can.view && c.user && (
                  <Button size="sm" variant="outline" onClick={() => filter({ user: c.user })}>
                    该用户的日志
                  </Button>
                )}
                {me.can.view && c.outcome === "denied" && (
                  <Button size="sm" variant="outline" render={<Link to="/policies" />}>
                    访问策略
                  </Button>
                )}
              </div>
            </div>
          </>
        )}
      </SheetContent>
    </Sheet>
  )
}
