import { createRouter } from "@tanstack/react-router"

import { Failed, Loading, Missing } from "@/components/page"
import { routeTree } from "./routeTree.gen"

export function getRouter() {
  return createRouter({
    routeTree,
    scrollRestoration: true,
    defaultGcTime: 0, // 离开页面就不留数据，免得回来时按旧的内容改
    defaultPendingMs: 300,
    defaultPendingComponent: Loading,
    defaultErrorComponent: Failed,
    defaultNotFoundComponent: Missing,
    // 网址里的参数就是普通的 ?a=b，全部当成文字
    parseSearch: (s) => Object.fromEntries(new URLSearchParams(s)),
    stringifySearch: (search) => {
      const q = new URLSearchParams(Object.entries(search).filter(([, v]) => v != null && v !== "") as [string, string][]).toString()
      return q && "?" + q
    },
  })
}

declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof getRouter>
  }
}
