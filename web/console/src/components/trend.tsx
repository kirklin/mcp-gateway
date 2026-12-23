// 一段时间里的趋势图：调用量是叠起来的柱子，故障是单色的柱子，成功率和耗时是线。
import { useEffect, useRef, useState, type KeyboardEvent } from "react"
import { cn } from "cn"

import { Cell, Grid, Row } from "@/components/bits"
import { metrics, rateScale, scale, slotMark, slotName, type Metric, type Span } from "@/lib/chart"
import { count } from "@/lib/format"
import type { Slot } from "@/lib/types"

export const series = [
  { key: "ok", name: "成功", fill: "fill-bar-ok", bg: "bg-bar-ok" },
  { key: "other", name: "未成功", fill: "fill-bar-other", bg: "bg-bar-other" },
  { key: "failed", name: "故障", fill: "fill-bar-failed", bg: "bg-bar-failed" },
] as const

export const Legend = () => (
  <div className="flex flex-wrap justify-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
    {series.map((s) => (
      <span key={s.key} className="flex items-center gap-1.5" title={s.key === "other" ? "无权限、请求无效、待用户处理等" : undefined}>
        <i className={cn("size-2 rounded-[2px]", s.bg)} />
        {s.name}
      </span>
    ))}
  </div>
)

type Props = { slots: Slot[]; metric?: Metric; span: Span; height?: number }

export function TrendTable({ slots, span }: Props) {
  return (
    <Grid head={["时间", "#成功", "#未成功", "#故障", "#成功率", "#P95 耗时"]}>
      {slots.map((s, i) => (
        <Row key={s.at}>
          <Cell>{slotName(slots, i, span)}</Cell>
          {series.map((k) => (
            <Cell key={k.key} num>
              {count(s[k.key])}
            </Cell>
          ))}
          <Cell num>{told("rate", s)}</Cell>
          <Cell num>{told("p95", s)}</Cell>
        </Row>
      ))}
    </Grid>
  )
}

function told(m: Metric, s: Slot) {
  const v = metrics[m].of(s)
  return v == null ? "—" : metrics[m].text(v)
}

export function Trend({ slots, metric = "calls", span, height = 180 }: Props) {
  const box = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(0)
  const [on, setOn] = useState(-1)
  useEffect(() => {
    const watch = new ResizeObserver(([e]) => setWidth(e.contentRect.width))
    watch.observe(box.current!)
    return () => watch.disconnect()
  }, [])
  const m = metrics[metric]
  const line = metric === "rate" || metric === "p95"
  const values = slots.map((s) => m.of(s))
  const known = values.filter((v) => v != null)
  const { floor, ceil, ticks } = metric === "rate" ? rateScale(Math.min(1, ...known)) : scale(Math.max(...known, metric === "p95" ? 100 : 4))
  const left = 14 + Math.max(...ticks.map((t) => m.text(t).length)) * 6.5
  const right = 4
  const top = 8
  const plot = height - top - 22
  const bottom = top + plot
  const band = Math.max(0, width - left - right) / slots.length
  const bar = Math.min(40, Math.max(2, band * 0.76))
  const x = (i: number) => left + band * (i + 0.5)
  const y = (v: number) => bottom - ((v - floor) / (ceil - floor)) * plot
  const marks = slots.map((_, i) => slotMark(slots, i, span))
  const gap = marks.findIndex(Boolean) < 0 ? 1 : slots.length / marks.filter(Boolean).length
  const skip = Math.max(1, Math.ceil(44 / Math.max(1, gap * band))) // 窄的时候隔几个写一个
  const shown = marks.map((t, i) => (t && marks.slice(i + 1).filter(Boolean).length % skip === 0 ? t : ""))
  const key = (e: KeyboardEvent) => {
    const move = { ArrowLeft: -1, ArrowRight: 1 }[e.key]
    if (!move) return
    e.preventDefault()
    setOn(Math.min(slots.length - 1, Math.max(0, (on < 0 ? slots.length : on) + move)))
  }
  return (
    <div ref={box} className="relative" style={{ height }} onPointerLeave={() => setOn(-1)}>
      {width > 0 && (
        <svg width={width} height={height} tabIndex={0} role="img" aria-label={`${m.name}趋势，可使用左右方向键逐个查看`} onKeyDown={key} onBlur={() => setOn(-1)} className="block rounded-md outline-none focus-visible:ring-3 focus-visible:ring-ring/35">
          {ticks.map((v) => (
            <g key={v}>
              <line className="stroke-border" x1={left} x2={width - right} y1={y(v) + 0.5} y2={y(v) + 0.5} />
              <text className="fill-muted-foreground text-[11px] tabular-nums" x={left - 8} y={y(v) + 4} textAnchor="end">
                {v || metric === "rate" ? m.text(v) : "0"}
              </text>
            </g>
          ))}
          {on >= 0 && !line && <rect className="fill-foreground/5" x={left + band * on} y={top} width={band} height={plot} />}
          {on >= 0 && line && <line className="stroke-muted-foreground/50" x1={x(on)} x2={x(on)} y1={top} y2={bottom} />}
          {line ? (
            <Line values={values} x={x} y={y} on={on} />
          ) : (
            slots.map((s, i) => <Bar key={s.at} slot={s} x={x(i) - bar / 2} width={bar} bottom={bottom} tall={(n) => (n / ceil) * plot} only={metric === "failed"} />)
          )}
          {shown.map(
            (t, i) =>
              t && (
                <text key={i} className="fill-muted-foreground text-[11px] tabular-nums" x={Math.min(x(i), width - right - t.length * 3)} y={bottom + 16} textAnchor="middle">
                  {t}
                </text>
              ),
          )}
          {slots.map((s, i) => (
            <rect key={s.at} className="fill-transparent" x={left + band * i} y={0} width={band} height={height} onPointerEnter={() => setOn(i)} />
          ))}
        </svg>
      )}
      {slots[on] && <Tip x={x(on)} flip={x(on) > width / 2} name={slotName(slots, on, span)} slot={slots[on]} metric={metric} />}
    </div>
  )
}

function Bar({ slot, x, width, bottom, tall, only }: { slot: Slot; x: number; width: number; bottom: number; tall: (n: number) => number; only: boolean }) {
  const parts = series.filter((s) => slot[s.key] > 0 && (!only || s.key === "failed"))
  let base = bottom
  return parts.map((s, n) => {
    const start = base - (n ? 1 : 0)
    const h = Math.max(1.5, tall(slot[s.key]) - (n ? 1 : 0))
    const r = n === parts.length - 1 ? Math.min(2, h, width / 2) : 0
    base = start - h
    return <path key={s.key} className={s.fill} d={`M${x},${start}v${-(h - r)}q0,${-r} ${r},${-r}h${width - 2 * r}q${r},0 ${r},${r}v${h - r}z`} />
  })
}

// Line 遇到没有调用的格子就断开，不能连过去，那里没有数。
function Line({ values, x, y, on }: { values: (number | null)[]; x: (i: number) => number; y: (v: number) => number; on: number }) {
  let d = ""
  values.forEach((v, i) => {
    if (v != null) d += `${values[i - 1] == null ? "M" : "L"}${x(i)} ${y(v)}`
  })
  const alone = (i: number) => values[i - 1] == null && values[i + 1] == null
  return (
    <>
      <path d={d} fill="none" className="stroke-line" strokeWidth="2" strokeLinejoin="round" strokeLinecap="round" />
      {values.map((v, i) => v != null && (i === on || alone(i)) && <circle key={i} cx={x(i)} cy={y(v)} r={i === on ? 4 : 2.5} className="fill-line stroke-card" strokeWidth={i === on ? 2 : 0} />)}
    </>
  )
}

// Tip 是指着的那一格的数字，在右半边时显示在左侧。
const Tip = ({ x, flip, name, slot, metric }: { x: number; flip: boolean; name: string; slot: Slot; metric: Metric }) => (
  <div role="status" className={cn("pointer-events-none absolute top-1 z-10 flex min-w-36 flex-col gap-1 rounded-md border bg-popover px-2.5 py-1.5 text-xs whitespace-nowrap shadow-md", flip && "-translate-x-full")} style={{ left: flip ? x - 12 : x + 12 }}>
    <p className="text-muted-foreground">{name}</p>
    {metric === "calls" ? (
      series.map((s) => (
        <div key={s.key} className="flex items-center gap-1.5">
          <i className={cn("size-2 rounded-[2px]", s.bg)} />
          <span className="flex-1">{s.name}</span>
          <b className="pl-4 font-medium text-strong tabular-nums">{count(slot[s.key])}</b>
        </div>
      ))
    ) : (
      <div className="flex items-center gap-1.5">
        <i className={cn("size-2 rounded-[2px]", metric === "failed" ? "bg-bar-failed" : "bg-line")} />
        <span className="flex-1">{metrics[metric].name}</span>
        <b className="pl-4 font-medium text-strong tabular-nums">{told(metric, slot)}</b>
      </div>
    )}
  </div>
)
