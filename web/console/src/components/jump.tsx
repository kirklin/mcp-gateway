// 搜索和跳转：在任何页面按 ⌘K，输入几个字就能打开菜单、MCP Server、上游服务、工具和智能体。
import { useNavigate } from "@tanstack/react-router"
import { SearchIcon } from "lucide-react"
import { useDeferredValue, useEffect, useRef, useState, useSyncExternalStore, type KeyboardEvent } from "react"
import { cn } from "cn"

import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { Spinner } from "@/components/ui/spinner"
import { get } from "@/lib/api"
import { matches } from "@/lib/format"
import type { Agent, Group, Source, Tool } from "@/lib/types"

export type Place = { to: string; name: string }
type Hit = Place & { group: string; note?: string; code?: boolean }

export const shortcut = /Mac|iPhone|iPad/.test(globalThis.navigator?.userAgent ?? "") ? "⌘K" : "Ctrl K"

let shown = false
const listeners = new Set<() => void>()
const show = (v: boolean) => {
  shown = v
  listeners.forEach((f) => f())
}
const listen = (f: () => void) => {
  listeners.add(f)
  return () => listeners.delete(f)
}
export const openJump = () => show(true)

export function Jump({ places }: { places: Place[] }) {
  const open = useSyncExternalStore(listen, () => shown, () => false)
  useEffect(() => {
    const key = (e: globalThis.KeyboardEvent) => {
      if (e.key.toLowerCase() !== "k" || !(e.metaKey || e.ctrlKey) || e.altKey || e.shiftKey) return
      if (!shown && document.querySelector("[role=dialog]")) return // 已经开着别的弹窗，不叠上去
      e.preventDefault()
      show(!shown)
    }
    addEventListener("keydown", key)
    return () => removeEventListener("keydown", key)
  }, [])
  return (
    <Dialog open={open} onOpenChange={show}>
      <DialogContent showCloseButton={false} className="top-[12vh] translate-y-0 gap-0 overflow-hidden p-0 sm:max-w-xl">
        <DialogTitle className="sr-only">搜索</DialogTitle>
        <Body places={places} />
      </DialogContent>
    </Dialog>
  )
}

function Body({ places }: { places: Place[] }) {
  const navigate = useNavigate()
  const [all, setAll] = useState<Hit[] | null>(null)
  const [q, setQ] = useState("")
  const [on, setOn] = useState(0)
  const list = useRef<HTMLUListElement>(null)
  useEffect(() => {
    let live = true
    // 有一样读不到，其他的照样能搜。
    const read = <T,>(path: string, to: (x: T) => Hit) =>
      get<T[]>(path).then(
        (rows) => rows.map(to),
        () => [],
      )
    Promise.all([
      read<Group>("/servers", (g) => ({ group: "MCP Server", to: `/servers/${g.id}`, name: g.slug, note: g.title, code: true })),
      read<Source>("/sources", (s) => ({ group: "上游服务", to: `/sources/${s.id}`, name: s.name, note: s.url })),
      read<Agent>("/agents", (a) => ({ group: "智能体", to: `/agents/${encodeURIComponent(a.id)}`, name: "@" + a.id, note: a.title === a.id ? "" : a.title })),
      read<Tool>("/tools", (t) => ({ group: "工具", to: `/tools/${t.id}`, name: t.name, note: `${t.source} · ${t.description || t.key}`, code: true })),
    ]).then((x) => live && setAll(x.flat()))
    return () => {
      live = false
    }
  }, [])

  const query = useDeferredValue(q.trim())
  const pages = places.map((p): Hit => ({ ...p, group: "页面" }))
  const found = query ? [...pages, ...(all ?? [])].filter((h) => matches(query, h.name, h.note ?? "", h.group)) : pages
  // 名称里就有的排在前面，每一类最多8个。
  const rank = (h: Hit) => (h.name.toLowerCase().startsWith(query.toLowerCase()) ? 0 : matches(query, h.name) ? 1 : 2)
  const groups = [...new Set(found.map((h) => h.group))].map((g) => [g, found.filter((h) => h.group === g).sort((a, b) => (query ? rank(a) - rank(b) : 0)).slice(0, query ? 8 : 20)] as const)
  const hits = groups.flatMap(([, x]) => x)
  const at = Math.min(on, hits.length - 1)
  useEffect(() => {
    list.current?.querySelector("[aria-selected=true]")?.scrollIntoView({ block: "nearest" }) // 新的浏览器会返回 Promise，不能当成返回值交给 React
  }, [at, query])

  const go = (h?: Hit) => {
    if (!h) return
    show(false)
    navigate({ to: h.to })
  }
  const key = (e: KeyboardEvent) => {
    if (e.nativeEvent.isComposing) return // 正在用输入法选字
    const move = { ArrowDown: 1, ArrowUp: -1 }[e.key]
    if (move && hits.length) {
      e.preventDefault()
      setOn((at + move + hits.length) % hits.length)
    } else if (e.key === "Enter") {
      e.preventDefault()
      go(hits[at])
    }
  }
  return (
    <>
      <div className="flex h-12 items-center gap-2.5 border-b px-4">
        <SearchIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
        <input
          autoFocus
          role="combobox"
          aria-expanded="true"
          aria-controls="jump"
          aria-activedescendant={hits[at] && `jump-${at}`}
          aria-label="搜索"
          className="min-w-0 flex-1 bg-transparent text-base outline-none placeholder:text-muted-foreground md:text-sm"
          placeholder="搜索页面、MCP Server、上游服务、工具或智能体"
          spellCheck={false}
          autoComplete="off"
          value={q}
          onChange={(e) => {
            setQ(e.target.value)
            setOn(0)
          }}
          onKeyDown={key}
        />
        {!all && query && <Spinner className="text-muted-foreground" />}
      </div>
      <ul ref={list} id="jump" role="listbox" aria-label="搜索结果" className="max-h-[min(26rem,60vh)] overflow-y-auto p-1.5">
        {groups.map(([group, rows]) => (
          <li key={group} role="group" aria-label={group}>
            {query && <p className="px-2.5 pt-2 pb-1 text-xs text-muted-foreground">{group}</p>}
            <ul role="none">
              {rows.map((h) => {
                const i = hits.indexOf(h)
                return (
                  <li key={h.to} id={`jump-${i}`} role="option" aria-selected={i === at} onPointerMove={() => i !== at && setOn(i)} onClick={() => go(h)} className="flex h-9 cursor-default items-center gap-3 rounded-md px-2.5 aria-selected:bg-accent">
                    <span className={cn("max-w-[60%] shrink-0 truncate", h.code && "font-mono text-[0.92em]")}>{h.name}</span>
                    {h.note && <span className="min-w-0 truncate text-xs text-muted-foreground">{h.note}</span>}
                  </li>
                )
              })}
            </ul>
          </li>
        ))}
        {!hits.length && <li className="px-3 py-8 text-center text-muted-foreground">{all ? "没有结果" : "正在加载"}</li>}
      </ul>
    </>
  )
}
