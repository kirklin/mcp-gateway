import { Link, createFileRoute, useBlocker } from "@tanstack/react-router"
import { useEffect, useState } from "react"

import { Act, Actions, Cell, Code, Copy, Facts, Grid, Muted, Notice, Row, Small, Tag, Tags, Time } from "@/components/bits"
import { ask, done, fail } from "@/components/dialogs"
import { Area, Owners, Search, Text, useFields } from "@/components/form"
import { ItemRow, Picker, itemOf, settingOf } from "@/components/group-tools"
import { Nothing, Page, Panel } from "@/components/page"
import { PlanView, offline, rollback, useCanPublish } from "@/components/release"
import { Button } from "@/components/ui/button"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { lines } from "@/lib/format"
import { need, useMe, words } from "@/lib/me"
import type { Group, GroupDetail, GroupItem, Plan, Source, Tool, Version } from "@/lib/types"
import { groupState, isOwner, ownerNames } from "@/lib/words"

export const Route = createFileRoute("/_app/servers/$id")({
  beforeLoad: need("view"),
  validateSearch: words("tab"),
  loader: async ({ params: { id } }) => {
    const [group, tools, sources, versions] = await Promise.all([get<GroupDetail>("/servers/" + id), get<Tool[]>("/tools"), get<Source[]>("/sources"), get<Version[]>(`/servers/${id}/versions`)])
    return { group, tools, sources, versions, plan: group.changed ? await get<Plan>(`/servers/${id}/plan`) : null }
  },
  component: GroupPage,
})

const fieldsOf = (g: Group) => ({ title: g.title, instructions: g.instructions, owners: g.owners.join("\n"), follows: g.follows })
const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)

function GroupPage() {
  const me = useMe()
  const { group: g, tools, sources, versions, plan } = Route.useLoaderData()
  const { tab = "tools" } = Route.useSearch()
  const navigate = Route.useNavigate()
  const refresh = useRefresh()
  const edit = me.can.edit || isOwner(me, g.owners)
  const release = useCanPublish()(g)
  const [items, setItems] = useState(g.items)
  const fields = useFields(fieldsOf(g))
  const reset = () => {
    setItems(g.items)
    fields.setAll(fieldsOf(g))
  }
  useEffect(reset, [g]) // 存好以后重新取回来的，才是现在的内容

  const moved = !same(items.map(settingOf), g.items.map(settingOf))
  const renamed = !same(fields.v, fieldsOf(g))
  const dirty = edit && (moved || renamed)
  useBlocker({
    enableBeforeUnload: () => dirty,
    shouldBlockFn: async ({ current, next }) => dirty && current.pathname !== next.pathname && !(await ask({ title: "离开该页面？", text: "离开后，未保存的修改将丢失。", action: "离开", danger: true })),
  })
  const save = async () => {
    if (renamed) await call("PUT", "/servers/" + g.id, { slug: g.slug, ...fields.v, owners: lines(fields.v.owners) })
    if (moved) await call("PUT", `/servers/${g.id}/tools`, items.map(settingOf))
    done("已保存，发布后生效")
    await refresh()
  }
  const remove = async () => {
    const yes = await ask({ title: `删除"${g.slug}"？`, text: "删除后，该 MCP Server 的配置和全部版本将无法恢复。工具不受影响。", action: "删除", danger: true, submit: () => call("DELETE", "/servers/" + g.id) })
    if (!yes) return
    done("已删除")
    await navigate({ to: "/servers", ignoreBlocker: true })
  }
  const go = (tab: string) => navigate({ search: tab === "tools" ? {} : { tab }, replace: true })
  return (
    <Tabs value={tab} onValueChange={(v) => v && go(String(v))} className="contents">
      <Page
        title={g.slug}
        tabs={
          <TabsList>
            <TabsTrigger value="tools">工具</TabsTrigger>
            <TabsTrigger value="connect">客户端接入</TabsTrigger>
            <TabsTrigger value="versions">版本</TabsTrigger>
            <TabsTrigger value="settings">设置</TabsTrigger>
          </TabsList>
        }
        tags={<Tags list={groupState(g)} />}
        actions={
          <>
            <Button variant="outline" render={<Link to="/calls" search={{ server: g.slug }} />}>
              调用日志
            </Button>
            {release && g.live > 0 && (
              <Act variant="outline" run={async () => (await offline(g)) && refresh()}>
                下线
              </Act>
            )}
            {edit && !g.live && (
              <Act variant="danger" run={remove}>
                删除
              </Act>
            )}
            {plan && tab !== "versions" && (
              <Button variant={release ? "default" : "outline"} onClick={() => go("versions")}>
                {release ? "发布" : "查看变更"}
              </Button>
            )}
          </>
        }
      >
        <TabsContent value="tools" className="flex flex-col gap-3">
          <Panel title="基本信息" pad>
            <Facts
              list={[
                ["端点", <Code text={`${me.baseURL}/${g.slug}/mcp`} />],
                ["描述", g.title],
                ["线上版本", g.live ? `版本${g.live}` : "无"],
                ["上次发布", g.liveAt && <><Time at={g.liveAt} exact />，{g.liveBy}</>],
                ["负责人", ownerNames(g.owners) || "未设置"],
                ["同步来源", sources.find((s) => s.id === g.follows)?.name],
                ["创建时间", <><Time at={g.createdAt} exact />，{g.createdBy}</>],
              ]}
            />
          </Panel>
          <ToolList items={items} set={setItems} tools={tools} edit={edit} />
        </TabsContent>
        <TabsContent value="connect">
          <Connect g={g} />
        </TabsContent>
        <TabsContent value="settings">
          <Panel pad>
            <fieldset disabled={!edit} className="flex max-w-3xl flex-col gap-4">
              <Text label="描述" hint="显示在 MCP Server 列表中。" {...fields.bind("title")} />
              <Area label="使用说明（Instructions）" rows={4} placeholder="例如：查询订单前，先用 search_orders 获取订单编号。金额单位为分。" hint="选填，客户端连接时作为 instructions 返回给模型。" {...fields.bind("instructions")} />
              <Search label="同步上游服务" none="不同步" disabled={!edit} options={sources.map((s) => [s.id, s.name])} hint="该上游服务新增的工具会自动加入，审核并发布后生效。" {...fields.bind("follows")} />
              {me.can.admin ? <Owners hint="负责人可以修改、发布和回滚该 MCP Server，留空则仅管理员可以发布。" {...fields.bind("owners")} /> : g.owners.length > 0 && <Small>负责人：{ownerNames(g.owners)}</Small>}
            </fieldset>
          </Panel>
        </TabsContent>
        <TabsContent value="versions" className="flex flex-col gap-3">
          {plan && (
            <Panel title="待发布的变更" pad>
              <PlanView key={plan.hash} g={g} plan={plan} dirty={dirty} />
            </Panel>
          )}
          <Panel title="历史版本">
            {versions.length ? (
              <Grid head={["版本", "状态", "#工具@sm", "备注@md", "发布人@sm", "发布时间", ""]}>
                {versions.map((v) => (
                  <Row key={v.number}>
                    <Cell className="text-strong">版本{v.number}</Cell>
                    <Cell>{v.live ? <Tag kind="good">线上版本</Tag> : <Muted>历史版本</Muted>}</Cell>
                    <Cell num from="sm">{v.tools}</Cell>
                    <Cell fill from="md" className="text-muted-foreground" title={v.note}>{v.note || "—"}</Cell>
                    <Cell from="sm">{v.createdBy}</Cell>
                    <Cell className="text-muted-foreground">
                      <Time at={v.createdAt} exact />
                    </Cell>
                    <Actions>
                      {release && !v.live && (
                        <Act size="sm" variant="outline" run={async () => (await rollback(g, v)) && refresh()}>
                          回滚
                        </Act>
                      )}
                    </Actions>
                  </Row>
                ))}
              </Grid>
            ) : (
              <Nothing>暂未发布</Nothing>
            )}
          </Panel>
        </TabsContent>
        {dirty && (
          <div className="sticky bottom-4 z-10 flex flex-wrap items-center justify-between gap-3 rounded-lg border bg-popover px-4 py-2.5 shadow-lg">
            <span>有未保存的修改</span>
            <div className="flex gap-2">
              <Button variant="outline" onClick={reset}>
                放弃修改
              </Button>
              <Act run={() => save().catch(fail)}>保存</Act>
            </div>
          </div>
        )}
      </Page>
    </Tabs>
  )
}

function Connect({ g }: { g: Group }) {
  const me = useMe()
  const url = `${me.baseURL}/${g.slug}/mcp`
  return (
    <div className="grid items-start gap-3 lg:grid-cols-2">
      {!g.live && <Notice className="lg:col-span-2">发布后，客户端才能访问该端点。</Notice>}
      <Panel title="Claude Code" pad>
        <Copy label="命令" text={`claude mcp add --transport http ${g.slug} ${url}`} />
        <Small>添加后，在 Claude Code 中输入 /mcp，选择 {g.slug} 并登录。</Small>
      </Panel>
      <Panel title="其他客户端" pad>
        <Copy label="配置" text={JSON.stringify({ mcpServers: { [g.slug]: { type: "http", url } } }, null, 2)} />
        <Small>支持 OAuth 的客户端，配置后登录即可。不支持的，可在「个人中心」中创建访问令牌。</Small>
      </Panel>
    </div>
  )
}

function ToolList({ items, set, tools, edit }: { items: GroupItem[]; set: (f: (old: GroupItem[]) => GroupItem[]) => void; tools: Tool[]; edit: boolean }) {
  const [adding, setAdding] = useState(false)
  const [open, setOpen] = useState<number | null>(null)
  const has = new Set(items.map((i) => i.toolId))
  return (
    <Panel
      title={`工具（${items.length}）`}
      side={
        edit && (
          <Button size="sm" variant="outline" aria-expanded={adding} onClick={() => setAdding(!adding)}>
            {adding ? "收起" : "添加工具"}
          </Button>
        )
      }
    >
      {adding && (
        <Picker
          tools={tools.filter((t) => !t.removedAt && !has.has(t.id))}
          add={(chosen) => {
            set((old) => [...old, ...chosen.map(itemOf)])
            setAdding(false)
          }}
        />
      )}
      {items.length ? (
        <ul className="divide-y">
          {items.map((i) => (
            <ItemRow
              key={i.toolId}
              i={i}
              edit={edit}
              open={open === i.toolId}
              toggle={() => setOpen(open === i.toolId ? null : i.toolId)}
              patch={(x) => set((old) => old.map((o) => (o.toolId === i.toolId ? { ...o, ...x } : o)))}
              drop={() => set((old) => old.filter((o) => o.toolId !== i.toolId))}
            />
          ))}
        </ul>
      ) : (
        !adding && <Nothing>暂无工具</Nothing>
      )}
    </Panel>
  )
}
