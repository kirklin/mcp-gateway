// 概览和调用日志上的统计。页面在前台时每分钟刷新一次，换时间范围时原来的图先留着。
import { useEffect, useState } from "react"

import { get } from "./api.ts"

const zone = Intl.DateTimeFormat().resolvedOptions().timeZone ?? "UTC"

// useStats 的 path 为空时什么都不取。turn 变了就重新取一次。
export function useStats<T>(path: string, turn = 0) {
  const [state, setState] = useState<{ path: string; data?: T; error?: Error }>({ path: "" })
  useEffect(() => {
    if (!path) return
    let live = true
    let asking = false
    const load = () => {
      if (asking || document.hidden) return
      asking = true
      get<T>(`${path}${path.includes("?") ? "&" : "?"}zone=${encodeURIComponent(zone)}`)
        .then(
          (data) => live && setState({ path, data }),
          (error) => live && setState((s) => ({ path, data: s.data, error })),
        )
        .finally(() => (asking = false))
    }
    load()
    const timer = setInterval(load, 60000)
    document.addEventListener("visibilitychange", load)
    return () => {
      live = false
      clearInterval(timer)
      document.removeEventListener("visibilitychange", load)
    }
  }, [path, turn])
  return { data: state.data, error: state.error, stale: state.path !== path }
}
