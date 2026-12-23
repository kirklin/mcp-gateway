// 排行：一行一条横着的柱子，名称写在柱子上，数字在右边。
import { Link } from "@tanstack/react-router"
import type { ReactNode } from "react"
import { cn } from "cn"

import { metrics, total, type Metric, type Span } from "@/lib/chart"
import type { Ranked } from "@/lib/types"

type Item = { r: Ranked; key: string; name: ReactNode; title: string; search: Record<string, string> }

export function Rank({ list, metric, span, name, none }: { list: Ranked[]; metric: Metric; span: Span; name: (r: Ranked) => Omit<Item, "r">; none: string }) {
  const m = metrics[metric]
  // 成功率低的排前面，其他的都是大的排前面。没有故障的不用列在故障排行里。
  const rows = list
    .map((r) => ({ ...name(r), r, v: m.of(r) ?? 0 }))
    .filter((x) => metric !== "failed" || x.v > 0)
    .sort((a, b) => (metric === "rate" ? a.v - b.v : b.v - a.v) || total(b.r) - total(a.r))
    .slice(0, 8)
  if (!rows.length) return <p className="py-6 text-center text-muted-foreground">{none}</p>
  const most = metric === "rate" ? 1 : Math.max(...rows.map((x) => x.v), 1)
  return (
    <ol className="flex flex-col gap-0.5">
      {rows.map((x) => (
        <li key={x.key}>
          <Link
            to="/calls"
            search={{ ...x.search, span, ...(metric === "failed" && { outcome: "failed,broken" }) } as never}
            className="group flex h-7 items-center gap-3 rounded-xs outline-none focus-visible:ring-3 focus-visible:ring-ring/35"
          >
            <span className="relative flex h-full min-w-0 flex-1 items-center overflow-hidden rounded-xs px-2">
              <i className={cn("absolute inset-y-0 left-0 rounded-xs transition-[width]", metric === "failed" ? "bg-bar-failed/20 group-hover:bg-bar-failed/30" : "bg-bar-ok/25 group-hover:bg-bar-ok/40")} style={{ width: `max(3px, ${(100 * x.v) / most}%)` }} />
              <span className="relative truncate text-strong" title={x.title}>
                {x.name}
              </span>
            </span>
            <span className="min-w-14 text-right tabular-nums">{m.text(x.v)}</span>
          </Link>
        </li>
      ))}
    </ol>
  )
}
