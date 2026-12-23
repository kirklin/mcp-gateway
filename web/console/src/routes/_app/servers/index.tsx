import { Link, createFileRoute } from "@tanstack/react-router"

import { Cell, Code, Grid, Muted, Row, Some, Tags, Time } from "@/components/bits"
import { ask } from "@/components/dialogs"
import { Nothing, Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { call, get } from "@/lib/api"
import { need, useMe } from "@/lib/me"
import type { Group } from "@/lib/types"
import { groupState, ownerNames } from "@/lib/words"

export const Route = createFileRoute("/_app/servers/")({
  beforeLoad: need("view"),
  loader: () => get<Group[]>("/servers"),
  component: Groups,
})

function Groups() {
  const me = useMe()
  const list = Route.useLoaderData()
  const navigate = Route.useNavigate()
  const create = () =>
    ask({
      title: "创建 MCP Server",
      action: "创建",
      fields: [
        { name: "slug", label: "名称", required: true, placeholder: "orders", hint: "用作端点路径，创建后不可修改。仅支持字母、数字、_ 和 -。" },
        { name: "title", label: "描述", placeholder: "订单和退款", hint: "选填，显示在 MCP Server 列表中。" },
      ],
      submit: async ({ slug, title }) => {
        const { id } = await call<{ id: number }>("POST", "/servers", { slug, title })
        await navigate({ to: "/servers/$id", params: { id: String(id) } })
      },
    })
  const add = me.can.edit && <Button onClick={create}>创建 MCP Server</Button>
  return (
    <Page title="MCP Server" text="每个 MCP Server 提供一组工具和独立的端点，供客户端连接。同一工具可加入多个 MCP Server 并分别配置。" actions={add}>
      <Panel>
        {list.length ? (
          <Some rows={list} step={100}>
            {(rows) => (
              <Grid head={["名称", "描述@md", "端点@xl", "#工具", "负责人@xl", "上次发布@sm", "状态"]}>
                {rows.map((g) => (
                  <Row key={g.id}>
                    <Cell title={g.slug}>
                      <Link to="/servers/$id" params={{ id: String(g.id) }} className="name">
                        {g.slug}
                      </Link>
                    </Cell>
                    <Cell fill from="md" title={g.title}>{g.title || <Muted />}</Cell>
                    <Cell from="xl" className="max-w-96 text-muted-foreground">
                      <Code text={`${me.baseURL}/${g.slug}/mcp`} />
                    </Cell>
                    <Cell num>{g.tools}</Cell>
                    <Cell from="xl" className="max-w-40" title={ownerNames(g.owners)}>{ownerNames(g.owners) || <Muted />}</Cell>
                    <Cell from="sm" className="text-muted-foreground">
                      <Time at={g.liveAt} />
                    </Cell>
                    <Cell className="max-w-none">
                      <Tags list={groupState(g)} />
                    </Cell>
                  </Row>
                ))}
              </Grid>
            )}
          </Some>
        ) : (
          <Nothing action={add}>暂无 MCP Server</Nothing>
        )}
      </Panel>
      <p className="text-xs text-muted-foreground">
        工具较多时，客户端可以连接聚合端点 <Code text={`${me.baseURL}/${me.discover}/mcp`} />，按需检索全部工具。
      </p>
    </Page>
  )
}
