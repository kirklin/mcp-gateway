// 审核一个工具的新版本：看更新、改说明、通过或拒绝。
import { useEffect, useState } from "react"

import { Act, Bullets, Notice, Params, Small, Tag, Tags } from "@/components/bits"
import { ask, done as said } from "@/components/dialogs"
import { Area, Check, Problem } from "@/components/form"
import { call, Failure, get } from "@/lib/api"
import { tidy } from "@/lib/format"
import { useMe } from "@/lib/me"
import type { Revision, ToolDetail } from "@/lib/types"
import { isOwner, ownerNames, type Kind } from "@/lib/words"

export type Pending = ToolDetail & { next: Revision }
export const risks = (r: Revision) => r.findings.filter((f) => f.level === "block")

export function ReviewForm({ d, can, done }: { d: Pending; can: boolean; done: () => Promise<unknown> }) {
  const me = useMe()
  const r = d.next
  const edit = me.can.edit || isOwner(me, d.owners)
  const [text, setText] = useState(r.description)
  const [write, setWrite] = useState(r.write)
  const [problem, setProblem] = useState<unknown>(null)
  useEffect(() => {
    setText(r.description)
    setWrite(r.write)
  }, [r.id, r.edits, r.description, r.write])
  const dirty = tidy(text) !== r.description || write !== r.write
  const blocked = risks(r).length > 0
  const attempt = (run: () => Promise<unknown>) => async () => {
    setProblem(null)
    try {
      await run()
    } catch (err) {
      setProblem(err)
    }
  }
  const save = () => call("PUT", "/tools/" + d.id, { description: text, write })
  const review = async (body: object) => {
    const { failed } = await call<{ failed: { error: string }[] }>("POST", "/review", [body])
    if (failed.length) throw new Failure(409, failed[0].error)
  }
  const approve = attempt(async () => {
    let next: Revision | null = r
    if (dirty) {
      // 先存下来，再通过存好的那一份
      await save()
      next = (await get<ToolDetail>("/tools/" + d.id)).next
      if (!next || next.description !== tidy(text) || next.write !== write) {
        await done()
        throw new Error("该工具已被他人修改，请重新审核。")
      }
    }
    const { id: revision, edits } = next
    const bad = risks(next)
    const pass = (force: boolean, note: string) => review({ revision, edits, approve: true, force, note })
    if (bad.length) {
      const yes = await ask({ title: "通过存在高风险项的工具？", text: bad.map((f) => `${f.where}：${f.text}`).join("；") + "。", input: { label: "通过理由", required: true }, action: "强制通过", danger: true, submit: (v) => pass(true, v.input) })
      if (!yes) return dirty && done()
    } else {
      await pass(false, "")
    }
    said("已通过，发布后生效")
    await done()
  })
  const reject = attempt(async () => {
    const yes = await ask({
      title: `驳回"${d.name}"？`,
      text: d.current ? "驳回后，线上版本保持不变。上游接口再次变更时，将重新进入审核。" : "驳回后，该工具不会发布。上游接口再次变更时，将重新进入审核。",
      input: { label: "原因（选填）" },
      action: "驳回",
      submit: (v) => review({ revision: r.id, edits: r.edits, approve: false, note: v.input }),
    })
    if (!yes) return
    said("已驳回")
    await done()
  })
  return (
    <div className="flex flex-col gap-4">
      {r.findings.length > 0 && (
        <Notice kind={blocked ? "bad" : "warn"}>
          <span>{blocked ? "安全扫描发现高风险项，处理后才能通过：" : "安全扫描警告："}</span>
          <Bullets items={r.findings.map((f) => `${f.where}：${f.text}`)} />
        </Notice>
      )}
      {d.changes.length > 0 && (
        <section className="flex flex-col gap-2">
          <h3 className="font-medium">与已通过版本的差异</h3>
          <Bullets items={d.changes} />
        </section>
      )}
      <Area label="工具描述" value={text} set={setText} disabled={!edit} hint="模型根据描述决定何时调用该工具，请写明用途、适用场景和执行结果。" />
      {r.sourceText && r.sourceText !== tidy(text) && (
        <details>
          <summary>接口定义中的描述</summary>
          <p className="mt-1.5 whitespace-pre-wrap text-muted-foreground">{r.sourceText}</p>
        </details>
      )}
      {d.current && d.current.description !== tidy(text) && (
        <details>
          <summary>已通过版本的描述</summary>
          <p className="mt-1.5 whitespace-pre-wrap text-muted-foreground">{d.current.description}</p>
        </details>
      )}
      <Check
        label="写操作"
        value={write}
        set={setWrite}
        disabled={!edit}
        hint={`${write === r.writeGuess ? "由网关自动识别，可手动修改。" : `网关识别为${r.writeGuess ? "写操作" : "只读"}，已手动修改。`}写操作默认在调用前请求用户确认。`}
      />
      <Shape r={r} />
      <Problem error={problem} />
      <div className="flex flex-wrap items-center gap-2">
        {can && (
          <>
            <Act run={approve}>通过</Act>
            <Act variant="outline" run={reject}>
              驳回
            </Act>
          </>
        )}
        {edit && dirty && (
          <Act
            variant="outline"
            run={attempt(async () => {
              await save()
              said("已保存，待审核")
              await done()
            })}
          >
            仅保存
          </Act>
        )}
        {!can && <Small>仅管理员{d.owners.length > 0 && "和" + ownerNames(d.owners)}可以审核</Small>}
        {me.twoPerson && r.editedBy === me.user.name && <Small>该版本由你提交，需由他人审核</Small>}
      </div>
    </div>
  )
}

// Shape 是工具的参数、请求地址和返回字段。
export const Shape = ({ r }: { r: Revision }) => (
  <>
    <section className="flex flex-col gap-2">
      <h3 className="font-medium">参数</h3>
      <Params schema={r.inputSchema} />
    </section>
    <Small className="break-words">
      目标主机：<code>{r.host || "—"}</code>
      {r.fields.length > 0 && (
        <span className="block">
          响应字段：{r.fields.slice(0, 30).join("、")}
          {r.fields.length > 30 && "等"}
        </span>
      )}
    </Small>
    <details>
      <summary>查看参数 Schema</summary>
      <pre className="mt-1.5 overflow-x-auto rounded-sm bg-muted p-3">{JSON.stringify(r.inputSchema, null, 2)}</pre>
    </details>
  </>
)

export function ToolState({ t }: { t: { removedAt: string | null; live: boolean; pending: boolean } }) {
  if (t.removedAt) return <Tag kind="bad">上游已移除</Tag>
  const list: [string, Kind][] = []
  if (t.live) list.push(["已通过", "good"])
  if (t.pending) list.push(["待审核", "info"])
  return <Tags list={list.length ? list : [["已驳回", "plain"]]} />
}
