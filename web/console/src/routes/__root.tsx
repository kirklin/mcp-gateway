import { HeadContent, Scripts, createRootRoute } from "@tanstack/react-router"
import type { ReactNode } from "react"

import { Toaster } from "@/components/ui/toast"
import icon from "@/assets/icon.svg?no-inline"
import styles from "../styles.css?url"

export const Route = createRootRoute({
  head: () => ({
    meta: [{ charSet: "utf-8" }, { name: "viewport", content: "width=device-width, initial-scale=1" }, { title: "MCP 网关" }],
    links: [
      { rel: "stylesheet", href: styles },
      { rel: "icon", href: icon, type: "image/svg+xml" },
    ],
  }),
  shellComponent: Document,
})

function Document({ children }: { children: ReactNode }) {
  return (
    <html lang="zh-CN">
      <head>
        <meta property="csp-nonce" /> {/* 有它在，组件就不会往网页里插入 <style>，网关的安全策略不允许那样做 */}
        <HeadContent />
      </head>
      <body>
        <Toaster aria-label="提示">{children}</Toaster>
        <Scripts />
      </body>
    </html>
  )
}
