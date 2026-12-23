// MCP Server 里的工具：添加、移除和每个工具的设置。
import { ChevronRightIcon } from "lucide-react"
import { useDeferredValue, useState } from "react"
import { cn } from "cn"

import { Muted, Rw, Small, Tag } from "@/components/bits"
import { Area, Check, Choose, Cols, Seek, Text } from "@/components/form"
import { Checkbox } from "@/components/ui/checkbox"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { count, lines, matches } from "@/lib/format"
import { useMe } from "@/lib/me"
import { blank, paramsOf } from "@/lib/schema"
import type { GroupItem, Mask, Schema, Setting, Tool } from "@/lib/types"
import { confirms, masks } from "@/lib/words"

export const settingOf = ({ toolId, alias, description, fixed, confirm, projection, mask, ratePerMin, timeoutMs }: GroupItem): Setting => ({ toolId, alias, description, fixed, confirm, projection, mask, ratePerMin, timeoutMs })

// itemOf 是刚加进来的工具的初始设置，和服务器上自动加入时的一样：写操作先请用户确认。
export const itemOf = (t: Tool): GroupItem => ({
  toolId: t.id,
  alias: "",
  description: "",
  fixed: {},
  confirm: t.write ? "client" : "",
  projection: !t.protocol.startsWith("mcp"),
  mask: null,
  ratePerMin: 0,
  timeoutMs: 0,
  name: t.name,
  source: t.source,
  protocol: t.protocol,
  write: t.write,
  live: t.live,
  pending: t.pending,
  removed: !!t.removedAt,
  original: t.description,
  parameters: null,
})

export function Picker({ tools, add }: { tools: Tool[]; add: (chosen: Tool[]) => void }) {
  const [q, setQ] = useState("")
  const [picked, setPicked] = useState(new Set<number>())
  const [n, setN] = useState(30)
  const query = useDeferredValue(q)
  const list = tools.filter((t) => matches(query, t.source, t.name, t.key, t.description))
  const pick = (id: number, on: boolean) =>
    setPicked((old) => {
      const s = new Set(old)
      if (on) s.add(id)
      else s.delete(id)
      return s
    })
  return (
    <div className="flex flex-col gap-3 border-b bg-muted/40 p-3">
      <div className="flex flex-wrap items-center gap-2">
        <Seek autoFocus className="min-w-48 flex-1" placeholder="搜索上游服务、名称或描述" value={q} set={setQ} />
        {list.length > 0 && (
          <Button variant="outline" onClick={() => setPicked(new Set([...picked, ...list.map((t) => t.id)]))}>
            全选（{count(list.length)}）
          </Button>
        )}
        <Button disabled={!picked.size} onClick={() => add(tools.filter((t) => picked.has(t.id)))}>
          添加{picked.size > 0 && `（${count(picked.size)}）`}
        </Button>
      </div>
      {list.length ? (
        <ul className="max-h-96 divide-y overflow-y-auto rounded-md border">
          {list.slice(0, n).map((t) => (
            <li key={t.id}>
              <label className="flex min-h-10 items-center gap-3 px-3 py-1.5 hover:bg-muted/50">
                <Checkbox checked={picked.has(t.id)} onCheckedChange={(v) => pick(t.id, v === true)} aria-label={t.name} />
                <span className="flex min-w-0 flex-1 items-center gap-1.5 sm:flex-none sm:basis-2/5 lg:basis-1/4">
                  <code className="truncate" title={t.name}>
                    {t.name}
                  </code>
                  {t.write && <Rw write />}
                </span>
                <span className="hidden min-w-0 flex-1 truncate text-muted-foreground sm:block" title={t.description}>
                  {t.description}
                </span>
                {!t.live && <Tag kind={t.pending ? "info" : "plain"}>{t.pending ? "待审核" : "已驳回"}</Tag>}
                <span className="hidden w-28 shrink-0 truncate text-muted-foreground md:block" title={t.source}>
                  {t.source}
                </span>
              </label>
            </li>
          ))}
          {list.length > n && (
            <li className="p-3">
              <Button size="sm" variant="outline" onClick={() => setN(n + 100)}>
                显示更多（{count(list.length - n)}）
              </Button>
            </li>
          )}
        </ul>
      ) : (
        <p className="text-muted-foreground">没有可添加的工具</p>
      )}
    </div>
  )
}

export function ItemRow({ i, open, toggle, edit, patch, drop }: { i: GroupItem; open: boolean; toggle: () => void; edit: boolean; patch: (x: Partial<Setting>) => void; drop: () => void }) {
  const fixed = Object.keys(i.fixed)
  const extra = [
    i.alias && `原名：${i.name}`,
    i.confirm && confirms[i.confirm],
    fixed.length > 0 && "固定参数 " + fixed.join("、"),
    i.mask && "自定义脱敏",
    i.ratePerMin > 0 && `限流${i.ratePerMin}次/分钟`,
    i.timeoutMs > 0 && `超时${i.timeoutMs / 1000}秒`,
  ].filter(Boolean) as string[]
  const name = i.alias || i.name
  const text = i.description || i.original
  return (
    <li>
      <div className="flex min-h-11 items-center gap-3 py-1.5 pr-3 pl-2 hover:bg-muted/50">
        <button type="button" aria-expanded={open} aria-label={`${open ? "收起" : edit ? "设置" : "查看"} ${name}`} onClick={toggle} className="flex min-w-0 flex-1 items-center gap-3 self-stretch rounded-md text-left outline-none focus-visible:ring-3 focus-visible:ring-ring/35">
          <span className="flex min-w-0 shrink-0 basis-full items-center gap-1.5 sm:basis-2/5 lg:basis-1/4">
            <ChevronRightIcon className={cn("size-4 shrink-0 text-muted-foreground transition-transform", open && "rotate-90")} aria-hidden="true" />
            <code className="truncate font-medium" title={name}>
              {name}
            </code>
            {i.write && <Rw write />}
          </span>
          <span className={cn("hidden min-w-0 flex-1 truncate sm:block", !text && "text-muted-foreground")} title={text}>
            {text || "暂无描述"}
          </span>
          <span className="hidden max-w-64 shrink-0 truncate text-xs text-muted-foreground lg:block" title={extra.join("，")}>
            {extra.join(" · ")}
          </span>
          <span className="hidden w-28 shrink-0 truncate text-muted-foreground md:block" title={i.source}>
            {i.source}
          </span>
        </button>
        {i.removed ? <Tag kind="bad">上游已移除</Tag> : !i.live && <Tag kind={i.pending ? "info" : "plain"}>{i.pending ? "待审核" : "已驳回"}，不会发布</Tag>}
        {edit && (
          <Button size="sm" variant="outline" onClick={drop}>
            移除
          </Button>
        )}
      </div>
      {open && (
        <fieldset disabled={!edit} className="flex flex-col gap-4 border-t bg-muted/30 p-3 sm:px-9 [&>*]:max-w-3xl">
          <Settings i={i} edit={edit} patch={patch} />
        </fieldset>
      )}
    </li>
  )
}

const maskModes: [string, string][] = [["default", "默认规则（身份证号、银行卡号、密钥）"], ["own", "自定义"], ["off", "不脱敏"]]

function Settings({ i, edit, patch }: { i: GroupItem; edit: boolean; patch: (x: Partial<Setting>) => void }) {
  const me = useMe()
  const mask = i.mask === null ? "default" : i.mask.types.length || i.mask.fields?.length ? "own" : "off"
  const number = (s: string) => Math.max(0, Number(s) || 0)
  return (
    <>
      <Cols>
        <Text code label="别名" placeholder={i.name} hint="留空则使用原名。" value={i.alias} set={(alias) => patch({ alias })} />
        <Choose
          label="调用前确认"
          disabled={!edit}
          value={i.confirm}
          set={(confirm) => patch({ confirm })}
          options={Object.entries(confirms)}
          hint={i.confirm === "page" ? "用户需在网关页面中批准，适用于退款等高风险操作。" : i.confirm === "client" ? "通过 MCP elicitation 在客户端内确认。客户端不支持时，降级为网页确认。" : i.write ? "该工具为写操作，调用前不会请求用户确认。" : "只读工具通常无需确认。"}
        />
      </Cols>
      <Area label="描述" placeholder={i.original} hint="仅在该 MCP Server 中生效，留空则使用工具的原始描述。" value={i.description} set={(description) => patch({ description })} />
      <Fixed schema={i.parameters} fixed={i.fixed} edit={edit} set={(fixed) => patch({ fixed })} />
      <Cols>
        <Text type="number" min={0} label="单用户限流（次/分钟）" placeholder="60" value={i.ratePerMin ? String(i.ratePerMin) : ""} set={(v) => patch({ ratePerMin: Math.round(number(v)) })} />
        <Text type="number" min={0} step="any" label="超时时间（秒）" placeholder="30" value={i.timeoutMs ? String(i.timeoutMs / 1000) : ""} set={(v) => patch({ timeoutMs: Math.round(number(v) * 1000) })} />
        <Choose
          label="响应脱敏"
          disabled={!edit}
          value={mask}
          set={(m) => patch({ mask: m === "default" ? null : m === "off" ? { types: [], fields: [] } : { types: [...me.mask.types], fields: [...(me.mask.fields ?? [])] } })}
          options={maskModes}
        />
      </Cols>
      {mask === "own" && i.mask && <OwnMask mask={i.mask} edit={edit} set={(mask) => patch({ mask })} />}
      {!i.protocol.startsWith("mcp") && <Check label="支持字段筛选" hint="开启后，工具会增加 _fields 参数，用于指定返回的字段，减少上下文占用。" value={i.projection} disabled={!edit} set={(projection) => patch({ projection })} />}
    </>
  )
}

function OwnMask({ mask, edit, set }: { mask: Mask; edit: boolean; set: (m: Mask) => void }) {
  const me = useMe()
  const [text, setText] = useState((mask.fields ?? []).join("\n"))
  return (
    <Cols>
      <div className="flex flex-col gap-2.5">
        <span className="font-medium">脱敏类型</span>
        {me.maskTypes.map((t) => (
          <Check key={t} label={masks[t] || t} value={mask.types.includes(t)} disabled={!edit} set={(on) => set({ ...mask, types: on ? [...mask.types, t] : mask.types.filter((x) => x !== t) })} />
        ))}
      </div>
      {/* 边打字边整理会把刚打的逗号吃掉，所以离开输入框时才整理 */}
      <Area code label="脱敏字段" rows={5} value={text} set={setText} onDone={() => set({ ...mask, fields: lines(text) })} hint="每行一个，不区分大小写，忽略下划线和连字符。" />
    </Cols>
  )
}

function Fixed({ schema, fixed, edit, set }: { schema: Schema | null; fixed: Record<string, unknown>; edit: boolean; set: (v: Record<string, unknown>) => void }) {
  const params = paramsOf(schema)
  if (!params.length) return <Small>无参数</Small>
  const put = (name: string, on: boolean, value?: unknown) => {
    const { [name]: _, ...rest } = fixed
    set(on ? { ...fixed, [name]: value } : rest)
  }
  return (
    <details open={Object.keys(fixed).length > 0}>
      <summary>固定参数</summary>
      <Small className="my-1.5">固定后，该参数对模型不可见，且无法覆盖。</Small>
      <div className="flex flex-col gap-2">
        {params.map(({ name, type }) => (
          <div key={name} className="flex min-h-8 flex-wrap items-start gap-3">
            <Check
              className="min-h-8 items-center"
              disabled={!edit}
              value={name in fixed}
              set={(on) => put(name, on, blank(type))}
              label={
                <span>
                  <code>{name}</code> <Muted className="text-xs">{type}</Muted>
                </span>
              }
            />
            {name in fixed && <Value name={name} type={type} value={fixed[name]} set={(v) => put(name, true, v)} />}
          </div>
        ))}
      </div>
    </details>
  )
}

function Value({ value, type, name, set }: { value: unknown; type: string; name: string; set: (v: unknown) => void }) {
  const [text, setText] = useState(type === "string" ? String(value) : JSON.stringify(value))
  const [bad, setBad] = useState(false)
  const input = (s: string) => {
    setText(s)
    if (type === "string") return set(s)
    try {
      set(JSON.parse(s))
      setBad(false)
    } catch {
      setBad(true)
    }
  }
  return (
    <div className="min-w-48 flex-1">
      <Input aria-label={name + " 的固定值"} value={text} onChange={(e) => input(e.target.value)} aria-invalid={bad} spellCheck={false} />
      {bad && <Small className="mt-1 text-destructive">JSON 格式错误，正确示例：10、true 或 {'{"a": 1}'}。当前仍使用上一个有效值。</Small>}
    </div>
  )
}
