// 时间、数字和列表给人看的写法。

const midnight = (d: Date) => +new Date(d.getFullYear(), d.getMonth(), d.getDate())
const date = (d: Date, year: boolean) => `${year ? d.getFullYear() + "年" : ""}${d.getMonth() + 1}月${d.getDate()}日`

export const moment = (d: Date, year = false) => `${date(d, year)} ${[d.getHours(), d.getMinutes(), d.getSeconds()].map((n) => String(n).padStart(2, "0")).join(":")}`

// ago 写相对时间：刚刚、5分钟前、3小时前、昨天、12月20日，不是今年的才写年份。还没到的时间也是这样。
export function ago(d: Date, now = new Date()) {
  const n = Math.abs(+now - +d) / 1000
  const after = d > now ? "后" : "前"
  const days = Math.round((midnight(d) - midnight(now)) / 864e5)
  if (n < 60) return d > now ? "即将" : "刚刚"
  if (n < 3600) return `${Math.floor(n / 60)}分钟${after}`
  if (days === 0) return `${Math.floor(n / 3600)}小时${after}`
  if (Math.abs(days) === 1) return days < 0 ? "昨天" : "明天"
  return date(d, d.getFullYear() !== now.getFullYear())
}

export const count = (n: number) => n.toLocaleString("zh-CN")
export const lines = (text: string) => text.split(/[\n,，]/).map((x) => x.trim()).filter(Boolean)
export const tidy = (s: string) => s.replace(/\r\n?/g, "\n").trim()

// matches 判断一段文字里有没有搜索框里的每一个词。
export function matches(q: string, ...text: string[]) {
  const all = text.join(" ").toLowerCase()
  return q.toLowerCase().split(/\s+/).every((w) => all.includes(w))
}

// suggest 从服务的地址里猜一个名称。
export function suggest(url: string) {
  const host = url.replace(/^[a-z]+:\/\//i, "").split(/[/:?]/)[0]
  const dull = ["www", "api", "com", "cn", "net", "org", "io", "dev", "svc", "cluster", "local", "internal"]
  return /^[\d.]+$/.test(host) ? "" : host.split(".").find((p) => p && !dull.includes(p)) || host
}

export const hostOf = (url: string) => {
  try {
    return new URL(url).host
  } catch {
    return ""
  }
}

export function toBase64(bytes: Uint8Array) {
  let s = ""
  for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  return btoa(s)
}
