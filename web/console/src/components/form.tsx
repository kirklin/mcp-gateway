// 表单。浏览器自带的提示跟着系统的语言走，不一定是中文，所以检查和提示都自己来。
import { SearchIcon } from "lucide-react"
import { createContext, use, useId, useRef, useState, type ComponentProps, type FormEvent, type ReactNode } from "react"
import { cn } from "cn"

import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Combobox, ComboboxContent, ComboboxEmpty, ComboboxInput, ComboboxItem, ComboboxList } from "@/components/ui/combobox"
import { Field, FieldContent, FieldDescription, FieldError, FieldLabel, FieldLegend, FieldSet } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { Notice, Skipped } from "@/components/bits"
import { Failure } from "@/lib/api"

type Control = HTMLInputElement | HTMLTextAreaElement
const Problems = createContext<{ of: Record<string, string>; clear: (name: string) => void }>({ of: {}, clear: () => {} })

function problemOf(el: Control) {
  const v = el.validity
  if (v.valueMissing || (el.required && !el.value.trim())) return `请填写${el.dataset.label}`
  if (v.badInput) return "请填写数字"
  if (el.minLength > 0 && el.value.length < el.minLength) return `至少${el.minLength}个字符`
  if (v.rangeUnderflow) return `不能小于${(el as HTMLInputElement).min}`
  if (v.rangeOverflow) return `不能大于${(el as HTMLInputElement).max}`
}

// Form 提交前检查必填项，提交时等结果，出错就把原因写在按钮上面。
export function Form({ submit, action = "保存", danger, children, extra, className, footer }: { submit: () => unknown; action?: string; danger?: boolean; children?: ReactNode; extra?: ReactNode; className?: string; footer?: string }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [of, setOf] = useState<Record<string, string>>({})
  const clear = (name: string) => setOf(({ [name]: _, ...rest }) => rest)
  const send = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    e.stopPropagation() // 弹窗写在页面的表单里面时，不要连外面的一起提交
    const found: Record<string, string> = {}
    let first: Control | undefined
    for (const el of e.currentTarget.elements as unknown as Iterable<Control>) {
      const text = el.dataset.label && !el.disabled && problemOf(el)
      if (!text) continue
      found[el.name] = text
      first ??= el
    }
    setOf(found)
    first?.focus()
    if (first) return
    setBusy(true)
    setError(null)
    try {
      await submit()
    } catch (err) {
      if (!(err instanceof Failure)) console.error(err)
      setError(err)
    } finally {
      setBusy(false)
    }
  }
  return (
    <form noValidate className={cn("flex max-w-3xl flex-col gap-4", className)} onSubmit={send}>
      <Problems value={{ of, clear }}>{children}</Problems>
      <Problem error={error} />
      <div className={cn("flex flex-wrap items-center gap-2", footer)}>
        <Button type="submit" variant={danger ? "destructive" : "default"} disabled={busy}>
          {busy && <Spinner />}
          {busy ? `正在${action}` : action}
        </Button>
        {extra}
      </div>
    </form>
  )
}

export function Problem({ error }: { error: unknown }) {
  if (!error) return null
  const { connect: id, skipped } = error instanceof Failure ? error.data : {}
  return (
    <Notice kind="bad">
      <span>{(error as Error).message}</span>
      {id && (
        <button type="button" className="w-fit link" onClick={() => connect(id)}>
          前往授权
        </button>
      )}
      {!!skipped?.length && <Skipped items={skipped} open />}
    </Notice>
  )
}

// connect 在新页面打开第三方的授权流程。
export function connect(id: number) {
  const form = Object.assign(document.createElement("form"), { method: "post", action: "/connect", target: "_blank" })
  form.append(Object.assign(document.createElement("input"), { type: "hidden", name: "credential", value: String(id) }))
  document.body.append(form)
  form.submit()
  form.remove()
}

export const Cols = ({ children }: { children: ReactNode }) => <div className="grid items-start gap-x-4 gap-y-5 sm:grid-cols-[repeat(auto-fit,minmax(13rem,1fr))]">{children}</div>

type Common = { label: string; hint?: ReactNode; className?: string }

function useProblem() {
  const id = useId()
  const { of, clear } = use(Problems)
  return { id, text: of[id], clear: () => of[id] && clear(id) }
}

// describe 把说明和报错关联到输入框，读屏软件会一起念出来。
const describe = (id: string, hint: ReactNode, text?: string) => [text && id + "-e", hint && id + "-h"].filter(Boolean).join(" ") || undefined

function Shell({ id, label, hint, text, className, children }: Common & { id: string; text?: string; children: ReactNode }) {
  return (
    <Field className={className} data-invalid={!!text}>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      {children}
      {text && <FieldError id={id + "-e"}>{text}</FieldError>}
      {hint && <FieldDescription id={id + "-h"} className="text-xs">{hint}</FieldDescription>}
    </Field>
  )
}

type TextProps = Common & { value: string; set: (v: string) => void; code?: boolean; invalid?: boolean; name?: string } & Omit<ComponentProps<typeof Input>, "value" | "onChange" | "name" | "className" | "ref">

export function Text({ label, hint, className, value, set, code, invalid, name = label, ...props }: TextProps) {
  const { id, text, clear } = useProblem()
  return (
    <Shell {...{ id, label, hint, text, className }}>
      <Input
        id={id}
        name={id}
        data-label={name}
        value={value}
        onChange={(e) => {
          set(e.target.value)
          clear()
        }}
        aria-invalid={!!text || invalid}
        aria-describedby={describe(id, hint, text)}
        autoComplete="off"
        {...(code && { spellCheck: false, autoCapitalize: "none" })}
        {...props}
      />
    </Shell>
  )
}

export function Area({ label, hint, className, value, set, code, name = label, onDone, ...props }: Common & { value: string; set: (v: string) => void; code?: boolean; name?: string; onDone?: () => void } & Omit<ComponentProps<"textarea">, "value" | "onChange" | "name" | "className">) {
  const { id, text, clear } = useProblem()
  return (
    <Shell {...{ id, label, hint, text, className }}>
      <Textarea
        id={id}
        name={id}
        data-label={name}
        value={value}
        onChange={(e) => {
          set(e.target.value)
          clear()
        }}
        onBlur={onDone}
        aria-invalid={!!text}
        aria-describedby={describe(id, hint, text)}
        {...(code && { spellCheck: false, autoCapitalize: "none", className: "font-mono text-xs" })}
        {...props}
      />
    </Shell>
  )
}

export type Choice<T extends string | number = string> = [value: T, name: string]

// name 写在下拉框里面，筛选时用，这样不用另外占一行写标签。
// 下拉框里空的值会被当成没有选，所以值前面都加上一个等号。
export function Pick<T extends string | number>({ value, set, options, label, name, id, className, disabled }: { value: T; set: (v: T) => void; options: Choice<T>[]; label?: string; name?: string; id?: string; className?: string; disabled?: boolean }) {
  return (
    <Select
      items={options.map(([v, label]) => ({ value: "=" + v, label }))}
      value={"=" + value}
      disabled={disabled}
      onValueChange={(v) => {
        const hit = options.find(([o]) => "=" + o === v)
        if (hit) set(hit[0])
      }}
    >
      <SelectTrigger id={id} aria-label={label ?? name} className={cn("w-full", name && "text-[1rem] md:text-sm", className)}>
        {name && <span className="text-sm text-muted-foreground">{name}</span>}
        <SelectValue />
      </SelectTrigger>
      <SelectContent alignItemWithTrigger={false} align="start" className="w-auto min-w-(--anchor-width) p-1">
        {options.map(([v, text]) => (
          <SelectItem key={v} value={"=" + v}>
            {text}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}

// Range 是顶栏上的时间范围。short 是前面灰底的缩写。
export function Range<T extends string>({ value, set, options }: { value: T; set: (v: T) => void; options: [value: T, name: string, short?: string][] }) {
  const now = options.find(([v]) => v === value)!
  return (
    <Select items={options.map(([value, label]) => ({ value, label }))} value={value} onValueChange={(v) => v && set(v as T)}>
      <SelectTrigger aria-label="时间范围" className="text-strong">
        {now[2] && <span className="rounded-xs bg-foreground/8 px-1 font-mono text-xs leading-4.5 text-muted-foreground">{now[2]}</span>}
        <SelectValue />
      </SelectTrigger>
      <SelectContent alignItemWithTrigger={false} align="end" className="w-auto min-w-(--anchor-width) p-1">
        {options.map(([v, name]) => (
          <SelectItem key={v} value={v}>
            {name}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}

// Filter 是筛选用的输入框，标签写在框里。按回车或离开时才生效，边打边查会查很多次。
export function Filter({ name, value, set, className }: { name: string; value: string; set: (v: string) => void; className?: string }) {
  const [text, setText] = useState(value)
  const [old, setOld] = useState(value)
  if (old !== value) {
    setOld(value)
    setText(value)
  }
  const send = () => text.trim() !== value && set(text.trim())
  return (
    <label className={cn("flex h-9 cursor-text items-center gap-2 rounded-sm border border-input bg-background px-2.5 focus-within:border-ring focus-within:ring-3 focus-within:ring-ring/20 md:h-7", className)}>
      <span className="text-sm whitespace-nowrap text-muted-foreground">{name}</span>
      <input
        className="w-full min-w-0 bg-transparent text-[1rem] outline-none placeholder:text-foreground md:text-sm"
        placeholder="全部"
        spellCheck={false}
        autoCapitalize="none"
        autoComplete="off"
        value={text}
        onChange={(e) => setText(e.target.value)}
        onBlur={send}
        onKeyDown={(e) => e.key === "Enter" && !e.nativeEvent.isComposing && send()}
      />
    </label>
  )
}

export function Choose<T extends string | number>({ label, hint, className, ...props }: Common & { value: T; set: (v: T) => void; options: Choice<T>[]; disabled?: boolean }) {
  const id = useId()
  return (
    <Shell {...{ id, label, hint, className }}>
      <Pick id={id} {...props} />
    </Shell>
  )
}

const said = (c: { type: string; count?: number; label?: string }) => (c.type === "removed" ? `已移除${c.label}` : c.count ? `${c.count}个结果` : "没有结果")

// Find 是能搜索的下拉框，选项可能很多时用它。none 是什么都不选时的叫法。
export function Find<T extends string | number>({ value, set, options, none, label, id, className, disabled }: { value: T | null; set: (v: T | null) => void; options: Choice<T>[]; none: string; label?: string; id?: string; className?: string; disabled?: boolean }) {
  const items = [{ value: "=", label: none }, ...options.map(([v, name]) => ({ value: "=" + v, label: name }))]
  return (
    <Combobox
      items={items}
      value={"=" + (value ?? "")}
      disabled={disabled}
      announcement={said}
      onValueChange={(v) => set(options.find(([o]) => "=" + o === v)?.[0] ?? null)}
    >
      <ComboboxInput id={id} aria-label={label} className={cn("w-full", className)} disabled={disabled} onFocus={(e) => e.currentTarget.select()} />
      <ComboboxContent>
        <ComboboxEmpty>没有结果</ComboboxEmpty>
        <ComboboxList>
          {(i: (typeof items)[number]) => (
            <ComboboxItem key={i.value} value={i.value}>
              {i.label}
            </ComboboxItem>
          )}
        </ComboboxList>
      </ComboboxContent>
    </Combobox>
  )
}

export function Search<T extends string | number>({ label, hint, className, ...props }: Common & { value: T | null; set: (v: T | null) => void; options: Choice<T>[]; none: string; disabled?: boolean }) {
  const id = useId()
  return (
    <Shell {...{ id, label, hint, className }}>
      <Find id={id} {...props} />
    </Shell>
  )
}

export function Check({ label, hint, value, set, disabled, className }: { label: ReactNode; hint?: ReactNode; value: boolean; set: (v: boolean) => void; disabled?: boolean; className?: string }) {
  const id = useId()
  return (
    <Field orientation="horizontal" data-disabled={disabled} className={cn("w-auto", className)}>
      <Checkbox id={id} checked={value} disabled={disabled} onCheckedChange={(v) => set(v === true)} aria-describedby={hint ? id + "-h" : undefined} />
      <FieldContent>
        <FieldLabel htmlFor={id} className="font-normal">
          {label}
        </FieldLabel>
        {hint && <FieldDescription id={id + "-h"} className="text-xs">{hint}</FieldDescription>}
      </FieldContent>
    </Field>
  )
}

export function Radios({ label, value, set, options }: { label: string; value: string; set: (v: string) => void; options: [value: string, name: string, hint?: string][] }) {
  const id = useId()
  return (
    <FieldSet>
      <FieldLegend variant="label">{label}</FieldLegend>
      <RadioGroup value={value} onValueChange={(v) => v && set(v)} aria-label={label}>
        {options.map(([v, name, hint]) => (
          <FieldLabel key={v} htmlFor={id + v} className="font-normal">
            <Field orientation="horizontal">
              <RadioGroupItem id={id + v} value={v} />
              <FieldContent>
                {name}
                {hint && <FieldDescription className="text-xs">{hint}</FieldDescription>}
              </FieldContent>
            </Field>
          </FieldLabel>
        ))}
      </RadioGroup>
    </FieldSet>
  )
}

// Seek 是列表上面的搜索框，边输入边筛选。
export const Seek = ({ value, set, placeholder, className, ...props }: { value: string; set: (v: string) => void; placeholder: string; className?: string; autoFocus?: boolean }) => (
  <div className={cn("relative", className)}>
    <SearchIcon className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground" aria-hidden="true" />
    <Input type="search" className="pl-7" placeholder={placeholder} aria-label="搜索" value={value} onChange={(e) => set(e.target.value)} {...props} />
  </div>
)

// Owners 是负责人的输入框，每行一个。
export const Owners = ({ value, set, hint, disabled }: { value: string; set: (v: string) => void; hint: string; disabled?: boolean }) => (
  <Area code label="负责人" rows={2} placeholder="zhangsan" value={value} set={set} disabled={disabled} hint={`每行一个用户名，角色使用 role:角色名 格式。${hint}`} />
)

// useFields 管一组字段。
export function useFields<T extends object>(initial: T) {
  const [v, setAll] = useState(initial)
  const sets = useRef<{ [K in keyof T]?: (x: T[K]) => void }>({})
  const put = <K extends keyof T>(k: K) => (sets.current[k] ??= (x: T[K]) => setAll((old) => ({ ...old, [k]: x })))
  return { v, setAll, bind: <K extends keyof T>(k: K) => ({ value: v[k], set: put(k)! }) }
}
