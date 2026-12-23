// 界面编译好的文件随 Go 程序一起发布，所以不装 Node 也能编译网关。
// 这里记下编译时源码的摘要，web 包的测试会核对，免得改了源码忘了重新编译。web/pages 里的网页用到了哪些样式，编译时也要看。
import { createHash } from "node:crypto"
import { globSync, readFileSync, rmSync, writeFileSync } from "node:fs"

const root = new URL("../", import.meta.url).pathname
const files = [...globSync("../pages/*.html", { cwd: root }), ...globSync("src/**/*", { cwd: root, withFileTypes: true }).filter((f) => f.isFile()).map((f) => `${f.parentPath}/${f.name}`.slice(root.length)), "package.json", "pnpm-lock.yaml", "vite.config.ts", "vite.gate.ts"].sort()
const sum = createHash("sha256")
for (const f of files) sum.update(f + "\0").update(readFileSync(root + f)).update("\0")
writeFileSync(root + "dist/source.sha256", sum.digest("hex") + "\n")
rmSync(root + "dist/server", { recursive: true, force: true }) // 只有静态文件要用
