import tailwindcss from "@tailwindcss/vite"
import { tanstackStart } from "@tanstack/react-start/plugin/vite"
import viteReact from "@vitejs/plugin-react"
import { defineConfig } from "vite"

// 开发时在本机跑一个网关，除了界面，其他请求都转给它。登录这类由网关生成的网页，样式也从它那里拿。
const gateway = process.env.GATEWAY || "http://localhost:8080"
const pages = ["/api", "/login", "/logout", "/connect", "/confirm", "/oauth", "/console/assets"]

export default defineConfig({
  base: "/console/",
  resolve: { tsconfigPaths: true },
  build: { license: { fileName: "licenses.md" } }, // 打包进来的第三方代码，许可证要求附上版权声明
  server: { port: 3000, proxy: Object.fromEntries(pages.map((p) => [p, { target: gateway, changeOrigin: false }])) },
  plugins: [tailwindcss(), tanstackStart({ spa: { enabled: true }, router: { basepath: "/console" } }), viteReact()],
})
