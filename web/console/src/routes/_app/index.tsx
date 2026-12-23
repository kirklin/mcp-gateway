import { Link, createFileRoute, redirect } from "@tanstack/react-router"
import { ArrowDownIcon, ArrowUpIcon, CheckIcon } from "lucide-react"
import { useState } from "react"
import { cn } from "cn"

import { Muted, Notice } from "@/components/bits"
import { Range } from "@/components/form"
import { Loading, Page, Panel } from "@/components/page"
import { Rank } from "@/components/rank"
import { Legend, Trend, TrendTable } from "@/components/trend"
import { Button } from "@/components/ui/button"
import { Card } from "@/components/ui/card"
import { change, metrics, spanOf, spans, total, type Metric, type Span } from "@/lib/chart"
import { count } from "@/lib/format"
import { useMe, words } from "@/lib/me"
import { useOverview } from "@/lib/overview"
import { useStats } from "@/lib/stats"
import type { Overview, Ranked, Stats } from "@/lib/types"

export const Route = createFileRoute("/_app/")({
  validateSearch: (s: Record<string, unknown>): { span?: string } => words("span")(s),
  beforeLoad: ({ context }) => {
    if (!context.me.can.view) throw redirect({ to: "/mine", replace: true })
  },
  component: Home,
})

function Home() {
  const { data, error } = useOverview()
  const span = spanOf(Route.useSearch().span)
  const navigate = Route.useNavigate()
  const stats = useStats<Stats>("/stats?span=" + span)
  const pick = <Range value={span} options={spans} set={(s) => navigate({ search: s === "day" ? {} : { span: s }, replace: true })} />
  if (!data) return <Page title="概览">{error ? <Notice kind="bad">{error.message}30秒后将自动刷新。</Notice> : <Loading />}</Page>
  const broken = error ?? stats.error
  return (
    <Page title="概览" tags={<Muted>{data.live ? `${count(data.live)}个 MCP Server 已上线，共${count(data.servers)}个` : "暂无已上线的 MCP Server"}</Muted>} range={pick}>
      {broken && <Notice kind="bad">{broken.message}以下为之前的数据，稍后将自动刷新。</Notice>}
      {data.behind && <Notice kind="warn">正在加载最新版本。如长时间未完成，请查看网关日志。</Notice>}
      {data.paused.length > 0 && (
        <Notice kind="warn">
          <span>以下工具连续失败，已触发熔断，上游恢复后自动解除：</span>
          <span>{data.paused.join("、")}</span>
        </Notice>
      )}
      {!data.live && <Start data={data} />}
      <Todo data={data} />
      {stats.data ? <Charts stats={stats.data} span={span} stale={stats.stale} /> : !stats.error && <Loading />}
    </Page>
  )
}

// Todo 只列要处理的事，没有就不显示。
function Todo({ data: { counts, changed } }: { data: Overview }) {
  const me = useMe()
  const list = (
    [
      [counts.broken, "上游同步失败", "/sources", true],
      [counts.pending, "待审核的工具", "/review"],
      [changed.length, "待发布的 MCP Server", "/releases"],
      [counts.found, "待添加的服务", "/discoveries"],
      [me.can.admin ? counts.signUps : 0, "待审核的注册申请", "/users"],
    ] as [number, string, string, boolean?][]
  ).filter(([n]) => n > 0)
  if (!list.length) return null
  return (
    <nav aria-label="待处理" className="flex flex-wrap items-center gap-2">
      {list.map(([n, name, to, bad]) => (
        <Button key={to} variant="outline" render={<Link to={to} />}>
          {name}
          <span className={cn("rounded-xs px-1 text-xs leading-4.5 tabular-nums", bad ? "bg-destructive/10 text-destructive" : "bg-foreground/8 text-muted-foreground")}>{count(n)}</span>
        </Button>
      ))}
    </nav>
  )
}

const order: Metric[] = ["calls", "rate", "failed", "p95"]

function Charts({ stats, span, stale }: { stats: Stats; span: Span; stale: boolean }) {
  const [metric, setMetric] = useState<Metric>("calls")
  const [table, setTable] = useState(false)
  const name = spans.find(([s]) => s === span)![1]
  const m = metrics[metric]
  const how = metric === "rate" ? "成功率从低到高" : `${m.name}从高到低`
  const none = metric === "failed" ? `${name}没有故障` : `${name}暂无调用`
  const ranks = [
    ["工具", stats.tools, toolName],
    ["MCP Server", stats.servers, serverName],
    ["调用方", stats.callers, callerName],
    ["客户端", stats.clients, clientName],
  ] as const
  return (
    <div className={cn("flex flex-col gap-3 transition-opacity", stale && "opacity-60")} aria-busy={stale}>
      <Card className="gap-0 py-0">
        <div role="group" aria-label="指标" className="grid grid-cols-2 lg:grid-cols-4">
          {order.map((k) => (
            <Figure key={k} metric={k} stats={stats} on={k === metric} pick={() => setMetric(k)} />
          ))}
        </div>
        <div className="flex flex-col gap-2 p-3">
          <div className="flex min-h-7 items-center justify-between gap-4">
            <span className="text-xs text-muted-foreground">{m.hint}</span>
            <Button size="sm" variant="ghost" className="text-muted-foreground" onClick={() => setTable(!table)}>
              {table ? "查看图表" : "查看表格"}
            </Button>
          </div>
          {table ? (
            <div className="max-h-96 overflow-y-auto rounded-md border">
              <TrendTable slots={stats.slots} span={span} />
            </div>
          ) : total(stats.total) ? (
            <>
              <Trend slots={stats.slots} metric={metric} span={span} height={224} />
              {metric === "calls" && <Legend />}
            </>
          ) : (
            <p className="flex h-56 items-center justify-center text-muted-foreground">{name}暂无调用</p>
          )}
        </div>
      </Card>
      {total(stats.total) > 0 && (
        <div className="grid gap-3 lg:grid-cols-2">
          {ranks.map(([title, list, name]) => (
            <Panel key={title} title={title} note={how} pad>
              <Rank list={list} metric={metric} span={span} name={name} none={none} />
            </Panel>
          ))}
        </div>
      )}
    </div>
  )
}

const toolName = ({ server = "", tool = "" }: Ranked) => ({
  key: `${server}/${tool}`,
  title: server ? `${server} / ${tool}` : tool,
  name: (
    <code>
      {server && <span className="text-muted-foreground">{server} / </span>}
      {tool}
    </code>
  ),
  search: { ...(server && { server }), tool } as Record<string, string>,
})

const callerName = ({ user = "", agent = "" }: Ranked) => ({
  key: `${user}/${agent}`,
  title: user || agent,
  name: user || `${agent || "未知客户端"}（机器身份）`,
  search: (user ? { user } : agent ? { agent } : {}) as Record<string, string>,
})

const serverName = ({ server = "" }: Ranked) => ({ key: server, title: server, name: <code>{server}</code>, search: { server } as Record<string, string> })

const clientName = ({ agent = "" }: Ranked) => ({ key: agent, title: agent, name: agent || "未知客户端", search: (agent ? { agent } : {}) as Record<string, string> })

// Figure 是一个指标，像一排标签页：选中的和下面的图连成一片，图和排行都换成它。
function Figure({ metric, stats, on, pick }: { metric: Metric; stats: Stats; on: boolean; pick: () => void }) {
  const m = metrics[metric]
  const v = m.of(stats.total)
  const d = change(metric, stats.total, stats.before)
  return (
    <button
      type="button"
      aria-pressed={on}
      title={m.hint}
      onClick={pick}
      className="flex flex-col items-start gap-0.5 border-r border-b bg-muted/50 px-3 py-2.5 text-left outline-none last:border-r-0 hover:bg-muted focus-visible:ring-3 focus-visible:ring-ring/35 focus-visible:ring-inset max-lg:even:border-r-0 aria-pressed:border-b-transparent aria-pressed:bg-card"
    >
      <span className={cn(on ? "text-strong" : "text-muted-foreground")}>{m.name}</span>
      <span className="text-[1.375rem] leading-7 font-medium text-strong tabular-nums">{v == null ? "—" : m.text(v)}</span>
      <span className="flex h-4.5 items-center gap-1 text-xs whitespace-nowrap text-muted-foreground">
        {d ? (
          <>
            较上个周期
            <span className={cn("flex items-center tabular-nums", d.good === true && "text-good", d.good === false && "text-destructive")}>
              {d.way === "up" && <ArrowUpIcon className="size-3" aria-label="上升" />}
              {d.way === "down" && <ArrowDownIcon className="size-3" aria-label="下降" />}
              {d.text}
            </span>
          </>
        ) : (
          "暂无上个周期的数据"
        )}
      </span>
    </button>
  )
}

// Start 带第一次用的人走一遍。
function Start({ data }: { data: Overview }) {
  const me = useMe()
  const { counts } = data
  const steps: [done: boolean, to: string, name: string, text: string][] = [
    [counts.sources > 0, "/sources/new", "添加上游服务", "填写接口定义的地址，由网关自动生成工具。"],
    [counts.tools > 0, "/review", "审核工具", "检查工具的描述和读写类型，审核通过后才能发布。"],
    [data.servers > 0, "/servers", "创建 MCP Server", "选择对外提供的工具，每个 MCP Server 有独立的端点。"],
    [counts.policies > 0, "/policies", "创建访问策略", "配置用户和智能体可以调用的工具，默认拒绝全部调用。"],
    [false, "/releases", "发布", "确认变更内容，发布后生效。"],
    [false, "/mine", "接入客户端", "在客户端中配置 MCP Server 的端点，或创建访问令牌。"],
  ]
  const next = steps.findIndex((s) => !s[0])
  return (
    <Panel title="快速开始" note={`已完成${steps.filter((s) => s[0]).length}/${steps.length}步`}>
      <ol className="grid gap-px bg-border sm:grid-cols-2 xl:grid-cols-3">
        {steps.map(([done, to, name, text], i) => (
          <li key={name} className="flex gap-2.5 bg-card p-3">
            <span className={cn("flex size-5 shrink-0 items-center justify-center rounded-full border text-xs tabular-nums", done && "border-transparent bg-good/12 text-good", i === next && "border-transparent bg-primary text-primary-foreground")}>{done ? <CheckIcon className="size-3" aria-label="已完成" /> : i + 1}</span>
            <span className="flex min-w-0 flex-col gap-0.5">
              {me.can.edit ? (
                <Link to={to} className="name w-fit font-medium">
                  {name}
                </Link>
              ) : (
                <span className="font-medium text-strong">{name}</span>
              )}
              <span className="text-muted-foreground">{text}</span>
            </span>
          </li>
        ))}
      </ol>
    </Panel>
  )
}
