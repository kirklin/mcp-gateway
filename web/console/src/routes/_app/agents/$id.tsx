import { Link, createFileRoute, notFound } from "@tanstack/react-router"
import { useEffect, useState } from "react"

import { AgentForm, agentInput } from "@/components/agent-form"
import { Act, Copy, Facts, Notice, Small, Tag, Time } from "@/components/bits"
import { ask, done } from "@/components/dialogs"
import { Once } from "@/components/once"
import { Nothing, Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { need, useMe } from "@/lib/me"
import { takeSecret } from "@/lib/secret"
import type { Agent } from "@/lib/types"
import { isOwner, ownerNames } from "@/lib/words"

export const Route = createFileRoute("/_app/agents/$id")({
  beforeLoad: need("view"),
  loader: async ({ params }) => {
    const a = (await get<Agent[]>("/agents")).find((a) => a.id === params.id)
    if (!a) throw notFound()
    return a
  },
  notFoundComponent: () => <Nothing action={<Button variant="outline" render={<Link to="/agents" />}>返回列表</Button>}>该智能体不存在</Nothing>,
  component: AgentPage,
})

function AgentPage() {
  const me = useMe()
  const a = Route.useLoaderData()
  const navigate = Route.useNavigate()
  const refresh = useRefresh()
  const [secret, setSecret] = useState("")
  useEffect(() => setSecret(takeSecret(a.id)), [a.id])
  const path = "/agents/" + a.id
  const rotate = async () => {
    const yes = await ask({ title: "轮换密钥？", text: "轮换后，旧密钥在24小时内仍有效，请在此期间完成替换。", action: "轮换", submit: async () => setSecret((await call<{ secret: string }>("POST", path + "/secret")).secret) })
    if (yes) await refresh()
  }
  const toggle = async () => {
    const set = () => call("PUT", path, { ...agentInput(a), disabled: !a.disabled })
    if (a.disabled) await set()
    else if (!(await ask({ title: `停用"${a.id}"？`, text: "停用后，该智能体及经其委托的调用将立即被拒绝。", action: "停用", danger: true, submit: set }))) return
    done(a.disabled ? "已启用" : "已停用")
    await refresh()
  }
  const remove = async () => {
    const yes = await ask({ title: `删除"${a.id}"？`, text: "删除后，该智能体的调用将立即被拒绝，且无法恢复。", action: "删除", danger: true, submit: () => call("DELETE", path) })
    if (!yes) return
    done("已删除")
    await navigate({ to: "/agents" })
  }
  return (
    <Page
      title={"@" + a.id}
      tags={a.disabled ? <Tag kind="bad">已停用</Tag> : <Tag kind="good">正常</Tag>}
      actions={
        <>
          <Button variant="outline" render={<Link to="/calls" search={{ agent: "@" + a.id }} />}>
            调用日志
          </Button>
          {(me.can.admin || isOwner(me, a.owners)) && a.hasSecret && (
            <Act variant="outline" run={rotate}>
              轮换密钥
            </Act>
          )}
          {me.can.admin && (
            <>
              <Act variant="outline" run={toggle}>
                {a.disabled ? "启用" : "停用"}
              </Act>
              <Act variant="danger" run={remove}>
                删除
              </Act>
            </>
          )}
        </>
      }
    >
      {secret && <Once title={`"${a.id}"的密钥`} text={secret} />}
      {a.oldUntil && new Date(a.oldUntil) > new Date() && (
        <Notice kind="warn">
          <span>
            旧密钥有效期至
            <Time at={a.oldUntil} exact />。
          </span>
        </Notice>
      )}
      <Panel title="基本信息" pad>
        <Facts
          list={[
            ["描述", a.title !== a.id && a.title],
            ["认证方式", a.issuer ? "工作负载令牌（JWT）" : "客户端密钥"],
            ["签发方", a.issuer && <code>{a.issuer}</code>],
            ["主体", a.subject && <code>{a.subject}</code>],
            ["负责人", ownerNames(a.owners) || "未设置"],
            ["上次使用", <Time at={a.usedAt} none="从未使用" exact />],
            ["注册时间", <><Time at={a.createdAt} exact />，{a.createdBy}</>],
          ]}
        />
      </Panel>
      <Connect a={a} />
      {me.can.admin && (
        <AgentForm
          key={a.id}
          old={a}
          saved={async (_, secret) => {
            if (secret) setSecret(secret)
            done("已保存，立即生效")
            await refresh()
          }}
        />
      )}
    </Page>
  )
}

// Connect 写清楚智能体的代码里要怎么做。
function Connect({ a }: { a: Agent }) {
  const me = useMe()
  const url = me.baseURL + "/oauth/token"
  const proof = a.issuer
    ? ["-d client_assertion_type=urn:ietf:params:oauth:client-assertion-type:jwt-bearer", '--data-urlencode client_assertion="$TOKEN"']
    : [`-u "${a.id}:$SECRET"`]
  const curl = (...args: string[]) => [`curl ${url}`, ...proof, ...args].join(" \\\n  ")
  return (
    <Panel title="获取访问令牌" pad>
      <Notice>
        <span>
          以机器身份调用前，需在
          <Link to="/policies" className="link">
            访问策略
          </Link>
          中为其创建策略。
        </span>
      </Notice>
      <div className="flex flex-col gap-2">
        <p>使用客户端凭证获取访问令牌，再连接 MCP Server：</p>
        <Copy label="命令" text={curl("-d grant_type=client_credentials", `-d resource=${me.baseURL}/orders/mcp`)} />
        <Small>将 orders 替换为 MCP Server 的名称。令牌有效期5分钟，仅限访问该 MCP Server。</Small>
      </div>
      <details>
        <summary>代表用户调用，或委托给其他智能体（Token Exchange）</summary>
        <div className="mt-2 flex flex-col gap-2">
          <Copy label="命令" text={curl("-d grant_type=urn:ietf:params:oauth:grant-type:token-exchange", "-d subject_token_type=urn:ietf:params:oauth:token-type:access_token", '--data-urlencode subject_token="$RECEIVED"', `-d resource=${me.baseURL}/orders/mcp`)} />
          <Small>
            $RECEIVED 为用户或上一级智能体提供的令牌。委托时，将 resource 设置为 {me.baseURL}/agents/目标智能体名称，并将换取的令牌传递给目标智能体。调用日志会记录完整的委托链。
          </Small>
        </div>
      </details>
    </Panel>
  )
}
