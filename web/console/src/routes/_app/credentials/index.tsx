import { Link, createFileRoute } from "@tanstack/react-router"

import { Act, Cell, Copy, Grid, Row, Time } from "@/components/bits"
import { ask, done } from "@/components/dialogs"
import { Nothing, Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { call, get } from "@/lib/api"
import { need, useMe } from "@/lib/me"
import type { Credential } from "@/lib/types"
import { credentialKinds } from "@/lib/words"

export const Route = createFileRoute("/_app/credentials/")({
  beforeLoad: need("view"),
  loader: () => get<Credential[]>("/credentials"),
  component: Credentials,
})

function Credentials() {
  const me = useMe()
  const list = Route.useLoaderData()
  const rotate = async () => {
    if (await ask({ title: "轮换签名密钥？", text: "轮换后，新密钥将在10分钟后启用。密钥每90天自动轮换。", action: "轮换", submit: () => call("POST", "/keys") })) done("已轮换，新密钥10分钟后启用")
  }
  const add = me.can.admin && <Button render={<Link to="/credentials/new" />}>添加凭证</Button>
  return (
    <Page title="凭证" text="网关调用上游服务时使用的凭证，仅发送至允许的目标主机。密钥加密存储且不可查看，修改后立即生效。" actions={add}>
      <Panel>
        {list.length ? (
          <Grid head={["名称", "类型@sm", "目标主机", "修改人@md", "上次修改@sm"]}>
            {list.map((c) => (
              <Row key={c.id}>
                <Cell title={c.name}>
                  {me.can.admin ? (
                    <Link to="/credentials/$id" params={{ id: String(c.id) }} className="name">
                      {c.name}
                    </Link>
                  ) : (
                    c.name
                  )}
                </Cell>
                <Cell from="sm">{credentialKinds[c.kind]?.[0] ?? c.kind}</Cell>
                <Cell fill className="text-muted-foreground" title={c.hosts.join("、")}>{c.hosts.join("、")}</Cell>
                <Cell from="md">{c.updatedBy}</Cell>
                <Cell from="sm" className="text-muted-foreground">
                  <Time at={c.updatedAt} />
                </Cell>
              </Row>
            ))}
          </Grid>
        ) : (
          <Nothing action={add}>暂无凭证</Nothing>
        )}
      </Panel>
      <Panel
        title="JWT 签名密钥"
        pad
        side={
          me.can.admin && (
            <Act size="sm" variant="outline" run={rotate}>
              轮换密钥
            </Act>
          )
        }
      >
        <p className="text-muted-foreground">
          使用「网关签发的 JWT」时，上游服务需通过 JWKS 获取公钥验签，并校验 iss 为 <code>{me.baseURL}</code>。
        </p>
        <Copy label="JWKS 地址" text={me.baseURL + "/.well-known/jwks.json"} />
      </Panel>
    </Page>
  )
}
