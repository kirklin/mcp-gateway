// 概览的数据，也是菜单上那些数字的来源。页面在前台时每30秒刷新一次。
import { useEffect, useSyncExternalStore } from "react"

import { get } from "./api.ts"
import type { Overview } from "./types.ts"

let state: { data?: Overview; error?: Error } = {}
let asking = false
const listeners = new Set<() => void>()

async function load() {
  if (asking) return
  asking = true
  try {
    state = { data: await get<Overview>("/overview") }
  } catch (error) {
    state = { data: state.data, error: error as Error } // 读不到的时候，已经有的数字先留着，下次重试
  } finally {
    asking = false
  }
  listeners.forEach((f) => f())
}

export function useOverview() {
  return useSyncExternalStore((f) => {
    listeners.add(f)
    return () => listeners.delete(f)
  }, () => state, () => state)
}

export function useRefreshOverview(on: boolean) {
  useEffect(() => {
    if (!on) return
    const refresh = () => document.hidden || load() // 页面在后台时不刷新，切回来马上补上
    load()
    const timer = setInterval(refresh, 30000)
    addEventListener("changed", load)
    document.addEventListener("visibilitychange", refresh)
    return () => {
      clearInterval(timer)
      removeEventListener("changed", load)
      document.removeEventListener("visibilitychange", refresh)
    }
  }, [on])
}
