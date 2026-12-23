// 图表的算法：刻度、指标，以及一段时间怎么写。
import { count } from "./format.ts"
import type { Slot, Tally } from "./types.ts"

// 刻度最多分成四格，每格是 1、2、5 乘以 10 的几次方。
export function scale(max: number) {
  max = Math.max(max, 1)
  const steps = [0, 1, 2, 3, 4, 5, 6, 7, 8].flatMap((p) => [1, 2, 5].map((n) => n * 10 ** p))
  const step = steps.find((s) => max / s <= 4) ?? max
  const ceil = Math.ceil(max / step) * step
  return { floor: 0, ceil, ticks: Array.from({ length: Math.round(ceil / step) + 1 }, (_, i) => i * step) }
}

// 成功率多半在九成以上，从零画起就是一条直线，所以按最低的那一格决定从哪里画起。
export function rateScale(min: number) {
  const ticks = min >= 0.9 ? [0.9, 0.95, 1] : min >= 0.8 ? [0.8, 0.9, 1] : min >= 0.5 ? [0.5, 0.75, 1] : [0, 0.25, 0.5, 0.75, 1]
  return { floor: ticks[0], ceil: 1, ticks }
}

export const total = (t: Tally) => t.ok + t.other + t.failed

const percent = (v: number) => (v > 0.999 && v < 1 ? "99.9%" : `${+(v * 100).toFixed(1)}%`) // 有没成功的，就不能写成100%
export const ms = (v: number) => (v < 1 ? "<1 ms" : v < 1000 ? `${count(Math.ceil(v))} ms` : `${+(v / 1000).toFixed(v < 10000 ? 2 : 1)} s`)

export type Metric = "calls" | "rate" | "failed" | "p95"
type Numbers = Tally & { p95: number }

// of 返回空，表示没有调用，算不出来。
export const metrics: Record<Metric, { name: string; hint: string; of: (t: Numbers) => number | null; text: (v: number) => string; better?: "up" | "down" }> = {
  calls: { name: "调用量", hint: "工具调用的总次数", of: total, text: count },
  rate: { name: "成功率", hint: "成功次数占调用量的比例", of: (t) => (total(t) ? t.ok / total(t) : null), text: percent, better: "up" },
  failed: { name: "故障", hint: "网关或上游服务出错，以及被熔断的次数", of: (t) => t.failed, text: count, better: "down" },
  p95: { name: "P95 耗时", hint: "95%的调用在该时间内完成", of: (t) => (total(t) ? t.p95 : null), text: ms, better: "down" },
}

// change 是和上个周期相比的变化。成功率写相差几个百分点，其他写变化了百分之几。
export function change(m: Metric, now: Numbers, before?: Numbers): { text: string; way: "up" | "down" | "same"; good?: boolean } | null {
  const a = before && metrics[m].of(before)
  const b = metrics[m].of(now)
  if (a == null || b == null || (a === 0 && b !== 0)) return null
  const d = m === "rate" ? (b - a) * 100 : a ? ((b - a) / a) * 100 : 0
  const n = Math.abs(d) < 10 ? +Math.abs(d).toFixed(1) : Math.round(Math.abs(d))
  if (!n) return { text: "持平", way: "same" }
  const way = d > 0 ? "up" : "down"
  return { text: m === "rate" ? `${n}个百分点` : `${count(n)}%`, way, good: metrics[m].better && metrics[m].better === way }
}

export type Span = "day" | "week" | "month"
export const spans: [Span, string, string][] = [["day", "最近24小时", "24h"], ["week", "最近7天", "7d"], ["month", "最近30天", "30d"]]
export const spanOf = (s?: string): Span => (s === "week" || s === "month" ? s : "day")

const pad = (n: number) => String(n).padStart(2, "0")
const hour = (d: Date) => `${pad(d.getHours())}:00`
const day = (d: Date) => `${d.getMonth() + 1}月${d.getDate()}日`

// slotName 是图上一格的完整写法，slotMark 是写在横轴上的，不用写的返回空。
export function slotName(slots: Slot[], i: number, span: Span) {
  const d = new Date(slots[i].at)
  if (span === "month") return day(d)
  const end = slots[i + 1] ? hour(new Date(slots[i + 1].at)).replace("00:00", "24:00") : "现在"
  return `${span === "week" ? day(d) + " " : ""}${hour(d)}至${end}`
}
export function slotMark(slots: Slot[], i: number, span: Span) {
  const d = new Date(slots[i].at)
  if (span === "day") return (slots.length - 1 - i) % 3 ? "" : hour(d)
  if (span === "week") return d.getHours() ? "" : `${d.getMonth() + 1}/${d.getDate()}`
  return (slots.length - 1 - i) % 4 ? "" : `${d.getMonth() + 1}/${d.getDate()}`
}
