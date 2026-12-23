// 弹窗和提示。任何地方都能调用，不用先在页面上摆好。
import { useState, useSyncExternalStore, type ReactNode } from "react"

import { Dialog, DialogClose, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Button } from "@/components/ui/button"
import { toast } from "@/components/ui/toast"
import { Area, Form, Text } from "@/components/form"

export const done = (text: string) => void toast.success(text)
export function fail(err: unknown) {
  console.error(err)
  toast.error((err as Error).message, { duration: 10000 })
}

type FieldSpec = { name: string; label: string; value?: string; type?: string; required?: boolean; minLength?: number; min?: number; max?: number; placeholder?: string; hint?: string; autoComplete?: string }
export type Ask = {
  title: string
  text?: ReactNode
  body?: ReactNode
  action?: string | null // 空表示只是告诉用户，不用回答
  danger?: boolean
  input?: { label: string; required?: boolean } // 一个大输入框，结果在 input 里
  fields?: FieldSpec[]
  submit?: (v: Record<string, string>) => unknown // 等它做完才关，出错就写在弹窗里
}
type Open = Ask & { id: number; answer: (v: Record<string, string> | null) => void }

let current: Open | null = null
let shown = false
const listeners = new Set<() => void>()
const notify = () => listeners.forEach((f) => f())
const listen = (f: () => void) => {
  listeners.add(f)
  return () => listeners.delete(f)
}

// ask 打开一个弹窗。取消返回 null，确定返回填的内容。
export function ask(opts: Ask) {
  return new Promise<Record<string, string> | null>((resolve) => {
    current = { ...opts, id: (current?.id ?? 0) + 1, answer: resolve }
    shown = true
    notify()
  })
}

function close(v: Record<string, string> | null) {
  shown = false
  notify()
  current?.answer(v)
}

export function Dialogs() {
  const open = useSyncExternalStore(listen, () => shown, () => false)
  const ask = useSyncExternalStore(listen, () => current, () => null)
  const [busy, setBusy] = useState(false)
  return (
    <Dialog open={open} onOpenChange={(v) => !v && close(null)} dismissible={!busy} closeOnOutsidePress={!ask?.fields && !ask?.input}>
      <DialogContent className="max-h-[calc(100dvh-2rem)] overflow-y-auto sm:max-w-md" showCloseButton={false}>
        {ask && <Body key={ask.id} ask={ask} busy={setBusy} />}
      </DialogContent>
    </Dialog>
  )
}

function Body({ ask, busy }: { ask: Open; busy: (v: boolean) => void }) {
  const [v, setV] = useState<Record<string, string>>(() => ({ input: "", ...Object.fromEntries((ask.fields ?? []).map((f) => [f.name, f.value ?? ""])) }))
  const put = (k: string) => (x: string) => setV((old) => ({ ...old, [k]: x }))
  const send = async () => {
    const answer = { ...v, input: v.input.trim() }
    busy(true)
    try {
      await ask.submit?.(answer)
      close(answer)
    } finally {
      busy(false)
    }
  }
  const cancel = <DialogClose render={<Button variant="outline" />}>{ask.action === null ? "关闭" : "取消"}</DialogClose>
  return (
    <>
      <DialogHeader>
        <DialogTitle className="leading-snug break-words">{ask.title}</DialogTitle>
        {ask.text && <DialogDescription>{ask.text}</DialogDescription>}
      </DialogHeader>
      {ask.body}
      {ask.action === null ? (
        <div className="flex justify-end">{cancel}</div>
      ) : (
        <Form submit={send} action={ask.action ?? "确定"} danger={ask.danger} extra={cancel} footer="flex-row-reverse">
          {ask.input && <Area label={ask.input.label} required={ask.input.required} value={v.input} set={put("input")} />}
          {ask.fields?.map(({ name, label, value: _, ...f }) => <Text key={name} code label={label} value={v[name]} set={put(name)} {...f} />)}
        </Form>
      )}
    </>
  )
}
