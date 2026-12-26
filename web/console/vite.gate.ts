import { defineConfig } from "vite"

// 登录和注册页是服务器生成的网页，不用控制台那一大包脚本，只要这一个小文件。接在控制台后面编译，放进同一个目录。
export default defineConfig({
  base: "/console/",
  publicDir: false,
  build: {
    outDir: "dist/client",
    emptyOutDir: false,
    rolldownOptions: { input: { gate: "src/gate/main.ts" }, output: { entryFileNames: "assets/[name]-[hash].js" } },
  },
})
