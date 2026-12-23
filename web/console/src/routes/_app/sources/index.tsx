import { Link, createFileRoute } from "@tanstack/react-router"

import { Cell, Grid, Muted, Row, Some, Tag, Time } from "@/components/bits"
import { Nothing, Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { get } from "@/lib/api"
import { count } from "@/lib/format"
import { need, useMe } from "@/lib/me"
import type { Source } from "@/lib/types"
import { protocolName } from "@/lib/words"

export const Route = createFileRoute("/_app/sources/")({
  beforeLoad: need("view"),
  loader: () => get<Source[]>("/sources"),
  component: Sources,
})

function Sources() {
  const me = useMe()
  const list = Route.useLoaderData()
  const add = me.can.edit && <Button render={<Link to="/sources/new" />}>添加上游服务</Button>
  return (
    <Page title="上游服务" text="网关根据上游服务的接口定义生成工具，并定期同步变更。" actions={add}>
      <Panel>
        {list.length ? (
          <Some rows={list} step={100}>
            {(rows) => (
              <Grid head={["名称", "协议@md", "地址@lg", "来源@xl", "#工具", "#待审核@sm", "上次同步@md", "状态"]}>
                {rows.map((s) => (
                  <Row key={s.id}>
                    <Cell title={s.name}>
                      <Link to="/sources/$id" params={{ id: String(s.id) }} className="name">
                        {s.name}
                      </Link>
                    </Cell>
                    <Cell from="md" className="text-muted-foreground">{protocolName(me, s.protocol)}</Cell>
                    <Cell fill from="lg" className="text-muted-foreground" title={s.url}>{s.url || "已上传接口定义"}</Cell>
                    <Cell from="xl" className="text-muted-foreground">{s.foundIn || "手动添加"}</Cell>
                    <Cell num>{count(s.tools)}</Cell>
                    <Cell num from="sm">
                      {s.pending > 0 ? (
                        <Link to="/review" search={{ source: String(s.id) }} className="link">
                          {count(s.pending)}
                        </Link>
                      ) : (
                        <Muted>0</Muted>
                      )}
                    </Cell>
                    <Cell from="md" className="text-muted-foreground">
                      <Time at={s.checkedAt} />
                    </Cell>
                    <Cell title={s.error}>{s.failures ? <Tag kind="bad">连续{s.failures}次同步失败</Tag> : s.missingSince ? <Tag kind="warn">已从发现源移除</Tag> : <Tag kind="good">正常</Tag>}</Cell>
                  </Row>
                ))}
              </Grid>
            )}
          </Some>
        ) : (
          <Nothing action={add}>暂无上游服务</Nothing>
        )}
      </Panel>
    </Page>
  )
}
