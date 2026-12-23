// 页面取数用的几个小工具。
import { useRouter } from "@tanstack/react-router"
import { useCallback, useEffect, useRef, useState } from "react"

import { fail } from "@/components/dialogs"
import { get } from "./api.ts"

// useRefresh 重新取当前页面的数据，取到之前原来的内容留在屏幕上。
export function useRefresh() {
  const router = useRouter()
  return useCallback(() => router.invalidate(), [router])
}

// useData 在组件里临时取一份数据，用在展开后才需要的内容上。
export function useData<T>(path: string) {
  const [state, setState] = useState<{ path: string; data?: T; error?: Error }>({ path })
  useEffect(() => {
    let live = true
    get<T>(path).then(
      (data) => live && setState({ path, data }),
      (error) => live && setState({ path, error }),
    )
    return () => {
      live = false
    }
  }, [path])
  return state.path === path ? state : { path }
}

// usePages 一页一页往前翻，每页100条。
export function usePages<T extends { id: number }>(path: string) {
  const [state, setState] = useState<{ rows: T[] | null; more: boolean; busy: boolean }>({ rows: null, more: false, busy: false })
  const run = useRef(0)
  const load = useCallback(
    async (before = 0) => {
      const n = ++run.current // 换了筛选条件后，之前的回答就不要了
      setState((s) => ({ ...s, busy: true }))
      try {
        const rows = await get<T[]>(`${path}${path.includes("?") ? "&" : "?"}before=${before}`)
        if (n === run.current) setState((s) => ({ rows: before ? [...(s.rows ?? []), ...rows] : rows, more: rows.length === 100, busy: false }))
      } catch (err) {
        if (n !== run.current) return
        setState((s) => ({ ...s, rows: s.rows ?? [], busy: false }))
        fail(err)
      }
    },
    [path],
  )
  useEffect(() => {
    load()
    return () => {
      run.current++
    }
  }, [load])
  return { ...state, next: () => load(state.rows?.at(-1)?.id), reload: () => load() }
}
