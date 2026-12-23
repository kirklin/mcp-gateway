// 常用的小组件。
import { CheckIcon, CircleAlertIcon, CircleCheckIcon, CopyIcon, InfoIcon, TriangleAlertIcon } from "lucide-react"
import { useState, type ComponentProps, type ReactNode } from "react"
import { cn } from "cn"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { fail } from "@/components/dialogs"
import { ago, count, moment } from "@/lib/format"
import { fieldsOf } from "@/lib/schema"
import type { Schema } from "@/lib/types"
import type { Kind } from "@/lib/words"

const tints: Record<Kind, string> = {
  plain: "bg-foreground/6 text-foreground/85 dark:bg-foreground/10",
  good: "bg-green-50 text-green-800 dark:bg-green-400/12 dark:text-green-400",
  warn: "bg-yellow-50 text-yellow-800 dark:bg-yellow-400/12 dark:text-yellow-400",
  bad: "bg-red-50 text-red-800 dark:bg-red-400/12 dark:text-red-400",
  info: "bg-blue-50 text-blue-800 dark:bg-blue-400/12 dark:text-blue-400",
}

// Tag 是带底色的小标签，状态和属性都用它。
export const Tag = ({ kind = "plain", children, title }: { kind?: Kind; children: ReactNode; title?: string }) => (
  <Badge className={cn("max-w-full align-middle", tints[kind])} title={title}>
    <span className="truncate">{children}</span>
  </Badge>
)
export const Tags = ({ list }: { list: [string, Kind][] }) => (
  <span className="inline-flex items-center gap-1 align-middle">
    {list.map(([text, kind]) => (
      <Tag key={text} kind={kind}>
        {text}
      </Tag>
    ))}
  </span>
)
export const Rw = ({ write }: { write: boolean }) => (write ? <Tag kind="warn">写操作</Tag> : <Tag>只读</Tag>)

const icons = { plain: InfoIcon, info: InfoIcon, good: CircleCheckIcon, warn: TriangleAlertIcon, bad: CircleAlertIcon }

export function Notice({ kind = "plain", children, className }: { kind?: Kind; children: ReactNode; className?: string }) {
  const Icon = icons[kind]
  return (
    <div role={kind === "bad" ? "alert" : undefined} className={cn("flex w-full gap-2 rounded-md px-3 py-2", kind === "plain" ? "bg-muted text-muted-foreground" : tints[kind], className)}>
      <Icon className="mt-0.5 size-4 shrink-0" aria-hidden="true" />
      <div className="flex min-w-0 flex-1 flex-col gap-1.5 break-words">{children}</div>
    </div>
  )
}

export const Muted = ({ children, className }: { children?: ReactNode; className?: string }) => <span className={cn("text-muted-foreground", className)}>{children ?? "—"}</span>
export const Small = ({ children, className }: { children: ReactNode; className?: string }) => <span className={cn("block text-xs text-muted-foreground", className)}>{children}</span>
export const Bullets = ({ items, className }: { items: ReactNode[]; className?: string }) => <ul className={cn("flex list-disc flex-col gap-1 pl-4 break-words", className)}>{items.map((x, i) => <li key={i}>{x}</li>)}</ul>

export const Skipped = ({ items, open }: { items: string[]; open?: boolean }) => (
  <details open={open} className="flex flex-col gap-1.5">
    <summary>{items.length}项未导入</summary>
    <Bullets items={items} className="mt-1.5 text-xs" />
  </details>
)

export function Time({ at, none = "—", exact }: { at?: string | null; none?: string; exact?: boolean }) {
  if (!at) return <Muted>{none}</Muted>
  const d = new Date(at)
  return (
    <time className="whitespace-nowrap" dateTime={at} title={moment(d, true)}>
      {exact ? moment(d) : ago(d)}
    </time>
  )
}

// Act 是一个按下去会等结果的按钮。出错就弹提示。
export function Act({ run, children, disabled, ...props }: { run: () => unknown; children: ReactNode } & Omit<ComponentProps<typeof Button>, "onClick" | "children">) {
  const [busy, setBusy] = useState(false)
  const click = async () => {
    setBusy(true)
    try {
      await run()
    } catch (err) {
      fail(err)
    } finally {
      setBusy(false)
    }
  }
  return (
    <Button {...props} type="button" disabled={busy || disabled} onClick={click}>
      {busy && <Spinner />}
      {children}
    </Button>
  )
}

function useCopy(text: string) {
  const [done, setDone] = useState(false)
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text)
      setDone(true)
      setTimeout(setDone, 1500, false)
    } catch {
      fail(new Error("无法复制，请手动选择并复制。"))
    }
  }
  return [done, copy] as const
}

// Code 是一行能复制的短文字，例如端点和编号。放不下就截断，复制的是完整的。
export function Code({ text, className }: { text: string; className?: string }) {
  const [done, copy] = useCopy(text)
  return (
    <span className={cn("inline-flex max-w-full items-center gap-1 align-middle", className)}>
      <code className="truncate" title={text}>
        {text}
      </code>
      <Button size="icon-xs" variant="ghost" className="-my-1 text-muted-foreground" aria-label={done ? "已复制" : `复制 ${text}`} title={done ? "已复制" : "复制"} onClick={copy}>
        {done ? <CheckIcon /> : <CopyIcon />}
      </Button>
    </span>
  )
}

export function Copy({ text, label }: { text: string; label?: string }) {
  const [done, copy] = useCopy(text)
  return (
    <div className="flex items-start gap-2 rounded-sm border bg-muted/50 py-0.5 pr-0.5 pl-2.5">
      <pre aria-label={label} tabIndex={0} className="min-w-0 flex-1 overflow-x-auto rounded-sm py-1 leading-relaxed outline-none focus-visible:ring-3 focus-visible:ring-ring/35">{text}</pre>
      <Button size="sm" variant="ghost" onClick={copy}>
        {done ? <CheckIcon /> : <CopyIcon />}
        {done ? "已复制" : "复制"}
      </Button>
    </div>
  )
}

type From = "sm" | "md" | "lg" | "xl"
const hide: Record<From, string> = { sm: "max-sm:hidden", md: "max-md:hidden", lg: "max-lg:hidden", xl: "max-xl:hidden" }

// Grid 是列表，一行只写一行字。表头以 # 开头的一列是数字，靠右对齐；
// 以 @lg 这样结尾的，窗口够宽才显示，对应的 Cell 要写上同样的 from。
export function Grid({ head, children, className }: { head: string[]; children: ReactNode; className?: string }) {
  return (
    <Table className={cn("[&_th]:px-3", className)}>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          {head.map((h, i) => {
            const [name, from] = h.replace("#", "").split("@")
            return (
              <TableHead key={i} scope="col" className={cn("h-9 font-medium text-muted-foreground", h.startsWith("#") && "text-right", from && hide[from as From])}>
                {name || <span className="sr-only">操作</span>}
              </TableHead>
            )
          })}
        </TableRow>
      </TableHeader>
      <TableBody>{children}</TableBody>
    </Table>
  )
}
export const Row = TableRow
// Cell 放不下就截断，完整的写在 title 里。fill 的一列占满剩下的宽度，wrap 的一列可以换行。
export const Cell = ({ className, num, fill, wrap, from, ...props }: ComponentProps<"td"> & { num?: boolean; fill?: boolean; wrap?: boolean; from?: From }) => (
  <TableCell className={cn("h-10 max-w-64 truncate px-3 py-1", num && "text-right tabular-nums", fill && "w-full max-w-0 min-w-28 sm:min-w-44", wrap && "min-w-44 whitespace-normal wrap-anywhere", from && hide[from], className)} {...props} />
)
export const Actions = ({ children }: { children: ReactNode }) => (
  <Cell className="w-px max-w-none">
    <div className="-my-1 flex items-center justify-end gap-1">{children}</div>
  </Cell>
)

// Facts 是详情页上的基本信息，一项一个名称和值。值为空的不显示。抽屉里窄，用 one 排成一列。
export function Facts({ list, one, className }: { list: [name: string, value: ReactNode][]; one?: boolean; className?: string }) {
  return (
    <dl className={cn("grid gap-x-8 gap-y-2.5", !one && "md:grid-cols-2 xl:grid-cols-[1.4fr_1fr_1fr]", className)}>
      {list
        .filter(([, v]) => v !== "" && v != null && v !== false)
        .map(([name, v]) => (
          <div key={name} className="flex min-w-0 gap-3">
            <dt className="w-20 shrink-0 text-muted-foreground">{name}</dt>
            <dd className="min-w-0 flex-1 wrap-anywhere">{v}</dd>
          </div>
        ))}
    </dl>
  )
}

// Some 先显示一部分，几千行一起显示会卡住浏览器。
export function Some<T>({ rows, step = 50, children }: { rows: T[]; step?: number; children: (rows: T[]) => ReactNode }) {
  const [n, setN] = useState(step)
  return (
    <>
      {children(rows.slice(0, n))}
      {rows.length > n && (
        <p className="flex items-center justify-center gap-3 border-t p-2 text-muted-foreground">
          还有{count(rows.length - n)}个
          <Button size="sm" variant="outline" onClick={() => setN(n + step * 2)}>
            显示更多
          </Button>
        </p>
      )}
    </>
  )
}

export function Params({ schema }: { schema?: Schema | null }) {
  const list = fieldsOf(schema)
  if (!list.length) return <p className="text-muted-foreground">无参数</p>
  return (
    <div className="overflow-hidden rounded-md border">
      <Grid head={["参数", "类型", "描述"]}>
        {list.map((p) => (
          <Row key={p.name}>
            <Cell className="max-w-72">
              <span className="flex items-center gap-1.5">
                <code className="truncate" title={p.name}>{p.name}</code>
                {p.required && <Tag>必填</Tag>}
              </span>
            </Cell>
            <Cell title={p.type}>
              <code>{p.type}</code>
            </Cell>
            <Cell fill wrap className="max-w-none">{p.text || <Muted />}</Cell>
          </Row>
        ))}
      </Grid>
    </div>
  )
}
