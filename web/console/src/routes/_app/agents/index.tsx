import { Link, createFileRoute } from "@tanstack/react-router"

import { Cell, Grid, Muted, Row, Tag, Time } from "@/components/bits"
import { Nothing, Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { get } from "@/lib/api"
import { need, useMe } from "@/lib/me"
import type { Agent } from "@/lib/types"
import { ownerNames } from "@/lib/words"

export const Route = createFileRoute("/_app/agents/")({
  beforeLoad: need("view"),
  loader: () => get<Agent[]>("/agents"),
  component: Agents,
})

function Agents() {
  const me = useMe()
  const list = Route.useLoaderData()
  const add = me.can.admin && <Button render={<Link to="/agents/new" />}>注册智能体</Button>
  return (
    <Page title="智能体" text="为智能体分配经过认证的身份，支持以机器身份调用和委托给其他智能体。由用户登录的客户端无需注册。" actions={add}>
      <Panel>
        {list.length ? (
          <Grid head={["名称", "描述@md", "认证方式@sm", "负责人@lg", "上次使用@sm", "状态"]}>
            {list.map((a) => (
              <Row key={a.id}>
                <Cell title={a.id}>
                  <Link to="/agents/$id" params={{ id: a.id }} className="name">
                    @{a.id}
                  </Link>
                </Cell>
                <Cell fill from="md" title={a.title}>{a.title !== a.id && a.title ? a.title : <Muted />}</Cell>
                <Cell from="sm">{a.issuer ? "工作负载令牌（JWT）" : "客户端密钥"}</Cell>
                <Cell from="lg" title={ownerNames(a.owners)}>{ownerNames(a.owners) || <Muted />}</Cell>
                <Cell from="sm" className="text-muted-foreground">
                  <Time at={a.usedAt} none="从未使用" />
                </Cell>
                <Cell>{a.disabled ? <Tag kind="bad">已停用</Tag> : <Tag kind="good">正常</Tag>}</Cell>
              </Row>
            ))}
          </Grid>
        ) : (
          <Nothing action={add}>暂无已注册的智能体</Nothing>
        )}
      </Panel>
    </Page>
  )
}
