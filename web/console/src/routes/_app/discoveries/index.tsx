import { Link, createFileRoute } from "@tanstack/react-router"
import { useState } from "react"

import { Act, Actions, Bullets, Cell, Grid, Muted, Row, Some, Tag, Time } from "@/components/bits"
import { ask, done } from "@/components/dialogs"
import { Find, Pick } from "@/components/form"
import { Nothing, Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { count } from "@/lib/format"
import { need, useMe, words } from "@/lib/me"
import type { Discovery, Found } from "@/lib/types"
import { everyText, finderName, isOwner, ownerNames, protocolName } from "@/lib/words"

export const Route = createFileRoute("/_app/discoveries/")({
  beforeLoad: need("view"),
  validateSearch: words("state", "from"),
  loader: async () => {
    const [sources, found] = await Promise.all([get<Discovery[]>("/discoveries"), get<Found[]>("/found")])
    return { sources, found }
  },
  component: Discoveries,
})

function Discoveries() {
  const me = useMe()
  const { sources, found } = Route.useLoaderData()
  const add = me.can.admin && <Button render={<Link to="/discoveries/new" />}>添加发现源</Button>
  return (
    <Page title="服务发现" text="定期从发现源同步可接入的服务。添加为上游服务后，工具仍需审核。" actions={sources.length > 0 && add}>
      <Panel title={sources.length > 0 && "发现源"}>
        {sources.length ? (
          <Grid head={["名称", "类型@sm", "#服务", "#待添加", "同步周期@lg", "上次同步@md", "状态"]}>
            {sources.map((d) => (
              <Row key={d.id}>
                <Cell title={d.name}>
                  <Link to="/discoveries/$id" params={{ id: String(d.id) }} className="name">
                    {d.name}
                  </Link>
                </Cell>
                <Cell from="sm" className="text-muted-foreground">{finderName(me, d.kind)}</Cell>
                <Cell num>{count(d.found)}</Cell>
                <Cell num>{d.new > 0 ? count(d.new) : <Muted>0</Muted>}</Cell>
                <Cell from="lg" className="text-muted-foreground">{d.kind === "register" ? "—" : everyText(d.everyMinutes)}</Cell>
                <Cell from="md" className="text-muted-foreground">
                  <Time at={d.checkedAt} none={d.kind === "register" ? "暂无注册" : "尚未同步"} />
                </Cell>
                <Cell fill title={d.error}>{d.failures ? <Tag kind="bad">连续{d.failures}次同步失败：{d.error}</Tag> : <Tag kind="good">{d.auto ? "正常，自动添加" : "正常"}</Tag>}</Cell>
              </Row>
            ))}
          </Grid>
        ) : (
          <Nothing action={add}>暂无发现源</Nothing>
        )}
      </Panel>
      {found.length > 0 && <Services found={found} sources={sources} />}
    </Page>
  )
}

const states: [string, string][] = [["new", "待添加"], ["changed", "有更新"], ["added", "已添加"], ["ignored", "已忽略"]]
const fits: Record<string, (f: Found) => boolean> = {
  new: (f) => f.state === "new",
  changed: (f) => f.state === "added" && (f.outdated || !!f.missingSince),
  added: (f) => f.state === "added",
  ignored: (f) => f.state === "ignored",
}

type Failure = { id: number; name: string; error: string }

function Services({ found, sources }: { found: Found[]; sources: Discovery[] }) {
  const me = useMe()
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
  const refresh = useRefresh()
  const [picked, setPicked] = useState(new Set<number>())
  const [progress, setProgress] = useState("")
  const from = found.filter((f) => !search.from || String(f.discoveryId) === search.from)
  const state = search.state && fits[search.state] ? search.state : "new"
  const list = from.filter(fits[state])
  const can = (f: Found) => me.can.edit || isOwner(me, f.owners)
  const mine = list.filter(can)
  const chosen = mine.filter((f) => picked.has(f.id))
  const filter = (next: { state?: string; from?: string }) => {
    setPicked(new Set())
    navigate({ search: (old) => ({ ...old, ...next }), replace: true })
  }
  // 添加一个服务要读它的接口定义，可能要几秒，所以分批来，让人看到进度。
  const handle = async (rows: Found[], action: "add" | "ignore" | "restore", verb: string) => {
    const failed: Failure[] = []
    const size = action === "add" ? 8 : 100
    try {
      for (let i = 0; i < rows.length; i += size) {
        if (rows.length > size) setProgress(`${i} / ${rows.length}`)
        const out = await call<{ failed: Failure[] }>("POST", "/found", { ids: rows.slice(i, i + size).map((f) => f.id), action })
        failed.push(...out.failed)
      }
    } finally {
      setProgress("")
      setPicked(new Set())
      await refresh()
    }
    if (!failed.length) return done(action === "add" ? `已${verb}${rows.length}个服务，请审核工具` : `已${verb}`)
    const name = (f: Failure) => f.name || rows.find((r) => r.id === f.id)?.name
    if (rows.length === 1) throw new Error(`${verb}"${name(failed[0])}"失败：${failed[0].error}。`)
    await ask({ title: `已${verb}${rows.length - failed.length}个，${failed.length}个失败`, body: <Bullets items={failed.map((f) => `${name(f)}：${f.error}。`)} />, action: null })
  }
  const pick = (id: number, on: boolean) =>
    setPicked((old) => {
      const s = new Set(old)
      if (on) s.add(id)
      else s.delete(id)
      return s
    })
  return (
    <>
      <div className="flex min-h-7 flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Pick name="状态" className="w-48" value={state} set={(state) => filter({ state })} options={states.map(([k, name]) => [k, `${name}（${count(from.filter(fits[k]).length)}）`])} />
          {sources.length > 1 && <Find label="发现源" className="w-48" none="全部发现源" value={search.from ?? null} set={(id) => filter({ from: id ?? undefined })} options={sources.map((d) => [String(d.id), d.name])} />}
        </div>
        {state === "new" && mine.length > 0 && (
          <div className="flex items-center gap-2">
            {chosen.length < mine.length && (
              <Button variant="ghost" onClick={() => setPicked(new Set(mine.map((f) => f.id)))}>
                全选（{count(mine.length)}）
              </Button>
            )}
            {chosen.length > 0 && (
              <>
                <Act variant="outline" run={() => handle(chosen, "ignore", "忽略")}>
                  忽略
                </Act>
                <Act run={() => handle(chosen, "add", "添加")}>{progress ? `正在添加（${progress}）` : `添加（${count(chosen.length)}）`}</Act>
              </>
            )}
          </div>
        )}
      </div>
      <Panel>
        {list.length ? (
          <Some key={`${state}/${search.from}`} rows={list}>
            {(rows) => (
              <Grid head={["服务", "描述@lg", "协议@md", "地址@md", "发现源@xl", "负责人@xl", "状态@sm", ""]}>
                {rows.map((f) => (
                  <Row key={f.id}>
                    <Cell title={f.source || f.name}>
                      <span className="flex items-center gap-2.5">
                        {state === "new" && can(f) && <Checkbox aria-label={"选择 " + f.name} checked={picked.has(f.id)} onCheckedChange={(v) => pick(f.id, v === true)} />}
                        {f.sourceId ? (
                          <Link to="/sources/$id" params={{ id: String(f.sourceId) }} className="truncate name">
                            {f.source || f.name}
                          </Link>
                        ) : (
                          <span className="truncate font-medium">{f.name}</span>
                        )}
                      </span>
                    </Cell>
                    <Cell from="lg" title={f.description}>{f.description || <Muted />}</Cell>
                    <Cell from="md" className="text-muted-foreground">{protocolName(me, f.protocol)}</Cell>
                    <Cell fill from="md" className="text-muted-foreground" title={f.url}>{f.url}</Cell>
                    <Cell from="xl" className="text-muted-foreground" title={f.discovery}>{f.discovery}</Cell>
                    <Cell from="xl" title={ownerNames(f.owners)}>{ownerNames(f.owners) || <Muted />}</Cell>
                    <Cell from="sm" title={f.error}>
                      <State f={f} />
                    </Cell>
                    <Actions>
                      {can(f) && f.state === "new" && f.error && me.can.edit && (
                        <Button size="sm" variant="outline" render={<Link to="/sources/new" search={{ found: String(f.id) }} />}>
                          手动添加
                        </Button>
                      )}
                      {can(f) && f.state === "new" && (
                        <Act size="sm" variant="outline" run={() => handle([f], "add", "添加")}>
                          {f.error ? "重试" : "添加"}
                        </Act>
                      )}
                      {can(f) && f.state === "added" && f.outdated && (
                        <Act size="sm" variant="outline" run={() => handle([f], "add", "更新")}>
                          更新
                        </Act>
                      )}
                      {can(f) && (f.state === "new" || (f.state === "added" && f.outdated)) && (
                        <Act size="sm" variant="outline" run={() => handle([f], "ignore", "忽略")}>
                          忽略
                        </Act>
                      )}
                      {can(f) && f.state === "ignored" && (
                        <Act size="sm" variant="outline" run={() => handle([f], "restore", "恢复")}>
                          恢复
                        </Act>
                      )}
                    </Actions>
                  </Row>
                ))}
              </Grid>
            )}
          </Some>
        ) : (
          <Nothing>{state === "new" ? "暂无待添加的服务" : "没有符合条件的服务"}</Nothing>
        )}
      </Panel>
    </>
  )
}

// State 先写要留意的情况，都没有时写现在是什么状态。
function State({ f }: { f: Found }) {
  if (f.missingSince) return <Tag kind="warn">已从发现源移除</Tag>
  if (f.state === "new" && f.error) return <Tag kind="bad">添加失败</Tag>
  if (f.state === "added" && f.outdated) return <Tag kind="info">发现源有更新</Tag>
  return <Tag kind={f.state === "added" ? "good" : "plain"}>{states.find(([k]) => k === f.state)?.[1]}</Tag>
}
