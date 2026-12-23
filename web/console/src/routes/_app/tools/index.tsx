import { Link, createFileRoute } from "@tanstack/react-router"
import { useDeferredValue, useState } from "react"

import { Cell, Grid, Muted, Row, Rw, Some } from "@/components/bits"
import { Find, Pick, Seek } from "@/components/form"
import { Nothing, Page, Panel } from "@/components/page"
import { ToolState } from "@/components/review"
import { Button } from "@/components/ui/button"
import { get } from "@/lib/api"
import { count, matches } from "@/lib/format"
import { need, useMe, words } from "@/lib/me"
import type { Tool } from "@/lib/types"

export const Route = createFileRoute("/_app/tools/")({
  beforeLoad: need("view"),
  validateSearch: words("source", "state"),
  loader: () => get<Tool[]>("/tools"),
  component: Tools,
})

const states: Record<string, [string, (t: Tool) => boolean]> = {
  "": ["全部", () => true],
  live: ["已通过", (t) => t.live && !t.removedAt],
  pending: ["待审核", (t) => t.pending && !t.removedAt],
  unused: ["未加入 MCP Server", (t) => t.live && !t.removedAt && !t.servers.length],
  gone: ["上游已移除", (t) => !!t.removedAt],
}

function Tools() {
  const me = useMe()
  const all = Route.useLoaderData()
  const { source, state = "" } = Route.useSearch()
  const navigate = Route.useNavigate()
  const [q, setQ] = useState("")
  const query = useDeferredValue(q)
  const fits = (states[state] ?? states[""])[1]
  const list = all.filter((t) => (!source || String(t.sourceId) === source) && fits(t) && matches(query, t.name, t.key, t.description))
  const filter = (next: { source?: string; state?: string }) => navigate({ search: (old) => ({ ...old, ...next }), replace: true })
  return (
    <Page title="工具" text="由上游服务生成的全部工具。">
      <div className="flex flex-wrap items-center gap-2">
        <Seek className="w-full sm:w-72" placeholder="搜索名称、接口或描述" value={q} set={setQ} />
        <Find label="上游服务" className="w-full sm:w-48" none="全部上游服务" value={source ?? null} set={(id) => filter({ source: id ?? undefined })} options={[...new Map(all.map((t) => [t.sourceId, t.source]))].map(([id, name]) => [String(id), name])} />
        <Pick name="状态" className="w-full sm:w-44" value={state} set={(state) => filter({ state })} options={Object.entries(states).map(([k, [name]]) => [k, name])} />
        <Muted className="ml-auto text-xs">共{count(list.length)}个</Muted>
      </div>
      <Panel>
        {list.length ? (
          <Some key={`${source}/${state}/${query}`} rows={list}>
            {(rows) => (
              <Grid head={["工具", "类型", "描述@md", "上游服务@sm", "接口@xl", "MCP Server@lg", "状态"]}>
                {rows.map((t) => (
                  <Row key={t.id}>
                    <Cell title={t.name}>
                      <Link to="/tools/$id" params={{ id: String(t.id) }} className="name">
                        <code>{t.name}</code>
                      </Link>
                    </Cell>
                    <Cell>
                      <Rw write={t.write} />
                    </Cell>
                    <Cell fill from="md" title={t.description}>{t.description || <Muted>暂无描述</Muted>}</Cell>
                    <Cell from="sm" className="max-w-40 text-muted-foreground">{t.source}</Cell>
                    <Cell from="xl" className="max-w-56 text-muted-foreground" title={t.key}>{t.key}</Cell>
                    <Cell from="lg" className="max-w-44" title={t.servers.join("、")}>{t.servers.join("、") || <Muted />}</Cell>
                    <Cell>
                      <ToolState t={t} />
                    </Cell>
                  </Row>
                ))}
              </Grid>
            )}
          </Some>
        ) : (
          <Nothing action={!all.length && me.can.edit && <Button variant="outline" render={<Link to="/sources/new" />}>添加上游服务</Button>}>{all.length ? "没有符合条件的工具" : "暂无工具"}</Nothing>
        )}
      </Panel>
    </Page>
  )
}
