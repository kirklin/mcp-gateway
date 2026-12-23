// 按 src/lib/wave.ts 的公式生成标志。改了公式或颜色以后运行 pnpm icon。
import { writeFileSync } from "node:fs"

import { edge, wave } from "../src/lib/wave.ts"

writeFileSync(
  new URL("../src/assets/icon.svg", import.meta.url),
  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="-44 -44 88 88">\n<rect x="-44" y="-44" width="88" height="88" rx="20" fill="#0a7aff"/>\n<path fill="#fff" stroke="#fff" stroke-width="${edge}" stroke-linejoin="round" d="${wave(0)}"/>\n</svg>\n`,
)
