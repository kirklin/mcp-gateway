// 生成 README 的图片：把网关按处理顺序逐层展开，一次发布服务的调用从上到下穿过每一层。
// 用法：node docs/images/gateway.mjs
// 英文版给 README.md 用，文件名带 zh-CN 的给 README.zh-CN.md 用。
import { writeFileSync } from "node:fs"

const themes = {
  light: { text: "#1f2328", dim: "#59636e", line: "#afb8c1", faint: "#d1d9e0", top: "#ffffff", side: "#eef1f4", cell: "#e2e7ec", blue: "#0a7aff", solid: "#0a7aff", wash: "#e6f1ff", back: "#ffffff" },
  dark: { text: "#f0f6fc", dim: "#9198a1", line: "#4d5761", faint: "#343c46", top: "#131920", side: "#1d242d", cell: "#28303a", blue: "#3b94ff", solid: "#0a7aff", wash: "#10294a", back: "#0d1117" },
}

// 每层的长、宽、厚，以及四次调用穿过的位置。单位是平面上的长度，画出来时再压成斜视角
const [A, B, thick] = [340, 150, 7]
const [kx, ky] = [0.9, 0.3]
const calls = [
  { x: 38, tool: "searchDocs", to: "MCP" },
  { x: 126, tool: "deployService", to: "HTTP", main: true },
  { x: 214, tool: "getMetrics", to: "gRPC" },
  { x: 302, tool: "deleteDatabase", denied: true },
]
const row = 70
const layers = [
  { z: 0, face: "auth" },
  { z: -66, face: "allow" },
  { z: -132, face: "limit" },
  { z: -198, face: "key" },
  { z: -264, face: "ask" },
]
const ground = -372
const n = (v) => +v.toFixed(1)

// 图上的文字。每层依次是名称、说明、这次调用在这一层的结果，授权多一行被拒绝的调用。
// wide 是名称里一个字的大约宽度，用来确定名称后面细线的起点；phone 是手机版的左边距、宽度和名称字号
const texts = {
  en: {
    file: "", font: 'system-ui,-apple-system,"Segoe UI",sans-serif', wide: 8.8, phone: [282, 594, 20],
    agent: ["Agents", "Claude Code, in-house agents", "Deploy web v1.4.2"],
    auth: ["Authentication", "Company SSO, OAuth", "alice, via Claude Code"],
    allow: ["Authorization", "By user, role and agent", "deployService allowed", "deleteDatabase denied"],
    limit: ["Rate limits", "Per user and per tool", "Call 1 of 10 this minute"],
    key: ["Credentials", "Encrypted, never sent to clients", "Deploy platform token added"],
    ask: ["Confirmation", "Writes confirmed by the user", "Confirmed by alice"],
    upstream: ["Upstream services", "No changes needed"],
  },
  zh: {
    file: ".zh-CN", font: 'system-ui,-apple-system,"PingFang SC","Microsoft YaHei","Noto Sans CJK SC",sans-serif', wide: 17, phone: [238, 552, 23],
    agent: ["智能体", "Claude Code、自研智能体", "服务 web，发布 v1.4.2"],
    auth: ["认证", "企业 SSO、OAuth", "alice，来自 Claude Code"],
    allow: ["授权", "按用户、角色和智能体", "允许 deployService", "拒绝 deleteDatabase"],
    limit: ["限流", "每个用户、每个工具", "本分钟第1次，上限10次"],
    key: ["凭证", "加密存储，不发给客户端", "附上发布平台的令牌"],
    ask: ["确认", "写操作由用户本人确认", "alice 已确认"],
    upstream: ["上游服务", "无需改造"],
  },
}

function draw(c, text, phone) {
  const [ox, W, big] = phone ? text.phone : [352, 880, 17], [oy, H, left] = [52, 540, phone ? 8 : 20]
  const at = (x, y, z = 0) => [n(ox + (x - y) * kx), n(oy + (x + y) * ky - z)]
  const poly = (ps, close = "z") => "M" + ps.map((p) => p.join(" ")).join("L") + close
  const arc = (cx, cy, r, z, a0, a1, step) => { const o = []; for (let a = a0; a <= a1; a += step) o.push(at(cx + r * Math.cos((a * Math.PI) / 180), cy + r * Math.sin((a * Math.PI) / 180), z)); return o }
  const ring = (x, y, r, z) => { const [cx, cy] = at(x, y, z); return `cx="${cx}" cy="${cy}" rx="${n(r * kx * Math.SQRT2)}" ry="${n(r * ky * Math.SQRT2)}"` }
  const round = (x, y, w, h, r, z) => poly([...arc(x + r, y + r, r, z, 180, 270, 18), ...arc(x + w - r, y + r, r, z, 270, 360, 18), ...arc(x + w - r, y + h - r, r, z, 0, 90, 18), ...arc(x + r, y + h - r, r, z, 90, 180, 18)])
  // 有厚度的圆角板
  const slab = (x, y, w, h, r, z, t, { top = c.top, side = c.side, edge = c.line } = {}) => {
    const e = r * (1 - Math.SQRT1_2)
    const [l0, l1, r0, r1] = [at(x + e, y + h - e, z), at(x + e, y + h - e, z - t), at(x + w - e, y + e, z), at(x + w - e, y + e, z - t)]
    return `<path d="${round(x, y, w, h, r, z - t)}" fill="${side}" stroke="${edge}"/><path d="${poly([l0, l1, r1, r0])}" fill="${side}"/><path d="M${l0}L${l1}M${r0}L${r1}" stroke="${edge}"/><path d="${round(x, y, w, h, r, z)}" fill="${top}" stroke="${edge}"/>`
  }
  const tone = (k) => (k.main ? c.blue : c.dim)
  // 允许和拒绝的标记：正对着画，不随板子倾斜
  const badge = (k, z, fill, ink, d) => `<g transform="translate(${at(k.x, row, z).join(" ")})"><circle r="8" fill="${fill}"/><path d="${d}" stroke="${ink}" stroke-width="1.8"/></g>`
  const alive = calls.filter((k) => !k.denied)

  const face = {
    // 每次调用都先识别身份
    auth: (z) => calls.map((k) => [11, 16].map((r) => `<ellipse ${ring(k.x, row, r, z)} stroke="${tone(k)}" opacity="${r === 11 ? 0.7 : 0.35}"/>`).join("")).join(""),
    // 权限表：一格是一个工具，实心是允许
    allow: (z) => {
      const on = ["110110111011011", "101101101110110", "111011011011101", "011101110110111"]
      const cells = { yes: "", no: "" }
      for (let r = 0; r < 4; r++) for (let i = 0; i < 15; i++) {
        const [x, y] = [16 + i * 22 - 11 + 0.5, row - 11 + r * 22]
        if (x + 20 > A - 8) continue
        const k = calls.find((q) => r === 0 && Math.abs(q.x - (x + 11)) < 11)
        if (k) continue
        cells[+on[r][i] ? "yes" : "no"] += poly([at(x + 2, y + 2, z), at(x + 20, y + 2, z), at(x + 20, y + 20, z), at(x + 2, y + 20, z)])
      }
      const own = alive.map((k) => `<path d="${poly([at(k.x - 9, row - 9, z), at(k.x + 9, row - 9, z), at(k.x + 9, row + 9, z), at(k.x - 9, row + 9, z)])}" fill="${tone(k)}" stroke="${tone(k)}"/>`).join("")
      return [`<path d="${cells.yes}" fill="${c.cell}"/><path d="${cells.no}" stroke="${c.faint}"/>${own}`, badge(calls.find((k) => k.denied), z, c.text, c.back, "M-3-3l6 6m0-6l-6 6")]
    },
    // 每个工具各有自己的额度，一格是一次
    limit: (z) => alive.map((k, i) => { const used = [6, 1, 8][i]; const bar = (a, b, color) => `<path d="${Array.from({ length: b - a }, (_, j) => poly([at(k.x - 27 + (a + j) * 6, 98, z), at(k.x - 27 + (a + j) * 6, 122, z)], "")).join("")}" stroke="${color}" stroke-width="2.4"/>`; return bar(used, 10, c.faint) + bar(0, used, tone(k)) }).join(""),
    // 每个上游服务的凭证
    key: (z) => alive.map((k) => { const [t, y, x] = [tone(k), 110, k.x - 26]; return `<ellipse ${ring(x + 8, y, 8, z)} stroke="${t}" stroke-width="1.8"/>` + `<path d="${poly([at(x + 16, y, z), at(x + 50, y, z), at(x + 50, y + 10, z)], "")}${poly([at(x + 40, y, z), at(x + 40, y + 8, z)], "")}" stroke="${t}" stroke-width="1.8"/>` }).join(""),
    // 只有写操作需要确认，所以只有一个对勾
    ask: (z) => ["", badge(calls.find((k) => k.main), z, c.solid, "#fff", "M-3.6 .3l2.5 2.5l4.9-5.2")],
  }

  // 调用的竖线：从上一层的底面到这一层的表面
  const beam = (k, z0, z1, end) => {
    const [x, y1] = at(k.x, row, z1), y0 = at(k.x, row, z0)[1], w = k.main ? 2.8 : 1.4
    return `<path d="M${x} ${y0}V${y1}" stroke="${tone(k)}" stroke-width="${w}"/>` + (end === "arrow" ? `<path d="M${x - 5} ${n(y1 - 7)}L${x} ${y1}L${x + 5} ${n(y1 - 7)}" stroke="${tone(k)}" stroke-width="${w}"/>` : end === "dot" ? `<ellipse cx="${x}" cy="${y1}" rx="${k.main ? 6 : 5}" ry="${k.main ? 2.6 : 2.1}" fill="${tone(k)}"/>` : "")
  }

  let art = "", words = ""
  // 上游服务
  for (const k of alive) {
    const s = 62, z = ground + 34
    art += slab(k.x - s / 2, row - s / 2, s, s, 7, z, 34, k.main ? { top: c.wash, side: c.wash, edge: c.blue } : {})
    const [tx, ty] = at(k.x, row + s / 2, z - 22)
    art += `<text class="to${k.main ? " on" : ""}" transform="matrix(${kx} ${ky} 0 1 ${tx} ${ty})">${k.to}</text>` + beam(k, layers.at(-1).z - thick, z, "arrow")
  }
  // 从下往上画，上面的层自然盖住下面的
  for (let i = layers.length - 1; i >= 0; i--) {
    const L = layers[i], [name, note, say, also] = text[L.face], up = i ? layers[i - 1].z - thick : 52, [body, over = ""] = [face[L.face](L.z)].flat()
    art += slab(0, 0, A, B, 16, L.z, thick) + body
    for (const k of calls) if (!k.denied || i < 2) art += beam(k, up, L.z, L.face === "allow" ? "" : "dot")
    art += over
    const [lx, ly] = at(0, B, L.z), [rx, ry] = at(A, 0, L.z)
    words += `<text class="name" x="${left}" y="${n(ly + 4)}">${name}</text>`
    if (phone) continue
    words += `<path d="M${n(left + name.length * text.wide + 12)} ${n(ly - 2)}H${n(lx - 4)}" stroke="${c.faint}"/><text x="${left}" y="${n(ly + 23)}">${note}</text><path d="M${n(rx + 4)} ${ry}H${n(rx + 26)}" stroke="${c.blue}"/><text class="say" x="${n(rx + 34)}" y="${n(ry + 4.5)}">${say}</text>` + (also ? `<text x="${n(rx + 34)}" y="${n(ry + 23)}">${also}</text>` : "")
  }
  // 工具名称
  for (const k of calls) {
    const [x, y] = at(k.x, row, 52), w = k.tool.length * (phone ? 8.5 : 7.3) + 20
    words += `<rect x="${n(x - w / 2)}" y="${n(y - 23)}" width="${n(w)}" height="23" rx="11.5" fill="${k.main ? c.solid : c.back}" stroke="${k.main ? c.solid : c.line}"/><text class="tool${k.main ? " main" : ""}" x="${x}" y="${n(y - 7.3)}">${k.tool}</text>`
  }
  const top = at(calls[0].x, row, 52)[1], low = at(0, B, ground)[1] - 14
  words += `<text class="name" x="${left}" y="${n(top - 7)}">${text.agent[0]}</text><text class="name" x="${left}" y="${n(low)}">${text.upstream[0]}</text>`
  if (!phone) {
    const main = calls.find((k) => k.main), [rx] = at(A, 0), py = n(at(main.x, row, 52)[1] - 11.5), by = n(at(main.x, row + 31, ground + 17)[1])
    words += `<text x="${left}" y="${n(top + 12)}">${text.agent[1]}</text><text x="${left}" y="${n(low + 19)}">${text.upstream[1]}</text>`
    words += `<path d="M${n(rx + 4)} ${py}H${n(rx + 26)}M${n(rx + 4)} ${by}H${n(rx + 26)}" stroke="${c.blue}"/><text class="say" x="${n(rx + 34)}" y="${n(py + 4.5)}">${text.agent[2]}</text><text class="say mono" x="${n(rx + 34)}" y="${n(by + 4.5)}">POST /services/web/deploy</text>`
  }
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${W} ${H}" fill="none" stroke-linecap="round" stroke-linejoin="round">
<style>text{font:13px ${text.font};fill:${c.dim}}.name{font-size:${big}px;font-weight:600;fill:${c.text}}.say{fill:${c.text}}.mono,.tool,.to{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:12px}.tool{fill:${c.text}${phone ? ";font-size:14px" : ""}}.tool,.to{text-anchor:middle}.main{fill:#fff;font-weight:600}.to{font-size:14px;font-weight:600}.on{fill:${c.blue}}</style>
${art}
${words}
</svg>
`
}

for (const text of Object.values(texts)) for (const [k, c] of Object.entries(themes)) {
  writeFileSync(new URL(`gateway-${k}${text.file}.svg`, import.meta.url), draw(c, text, false))
  writeFileSync(new URL(`gateway-${k}-phone${text.file}.svg`, import.meta.url), draw(c, text, true))
}
