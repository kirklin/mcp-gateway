// 标志和加载动画共用的公式：一圈波绕在圆柱上，只画朝前的半圈，x = R·sin φ，y = A·cos 4(φ − δ)。
// 正面看是字母 M。δ 变大，波就绕着圆柱往前走，每走四分之一圈又回到 M。
const R = 27 // 圆柱的半径
const A = 17 // 波的高度
const H = 6.5 // 丝带宽度的一半

export const turn = Math.PI / 2 // δ 走完这么多，图形和开始时一样
export const edge = 9 // 描边的粗细，让边角变圆

/** 丝带的轮廓，坐标以中心为原点，加上描边各边不超过32。 */
export function wave(d: number) {
  const n = 12
  const at = (h: number, v: number) => [R * Math.sin(h), A * Math.cos(4 * (h - d)) + v] as const
  const to = (h: number) => [R * Math.cos(h), -4 * A * Math.sin(4 * (h - d))] as const
  const p = (x: number, y: number) => `${+x.toFixed(1)} ${+y.toFixed(1)}`
  // 用每一点的切线接成三次曲线，12段就看不出折角
  const line = (h: number, v: number, s: number) => {
    let out = ""
    for (let i = 0; i < n; i++, h += s) {
      const [a, b, da, db] = [at(h, v), at(h + s, v), to(h), to(h + s)]
      out += `C${p(a[0] + (da[0] * s) / 3, a[1] + (da[1] * s) / 3)} ${p(b[0] - (db[0] * s) / 3, b[1] - (db[1] * s) / 3)} ${p(...b)}`
    }
    return out
  }
  const end = Math.PI / 2
  return `M${p(...at(-end, -H))}${line(-end, -H, Math.PI / n)}L${p(...at(end, H))}${line(end, H, -Math.PI / n)}z`
}

/** 过了 t 毫秒，波走到哪里。经过 M 的时候慢一点，看得清。 */
export function phase(t: number, period = 1600) {
  const u = (t % period) / period
  return turn * (u - (0.7 * Math.sin(2 * Math.PI * u)) / (2 * Math.PI))
}
