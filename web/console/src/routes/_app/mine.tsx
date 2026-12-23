import { createFileRoute } from "@tanstack/react-router"
import { ChevronRightIcon } from "lucide-react"
import { useEffect, useState } from "react"
import { cn } from "cn"

import { Act, Actions, Cell, Code, Copy, Grid, Muted, Row, Rw, Tag, Time } from "@/components/bits"
import { ask, done } from "@/components/dialogs"
import { connect } from "@/components/form"
import { Once } from "@/components/once"
import { Nothing, Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { count } from "@/lib/format"
import { useMe } from "@/lib/me"
import type { Connection, Mine as Data, MyGroup, Token } from "@/lib/types"

export const Route = createFileRoute("/_app/mine")({
  loader: () => get<Data>("/mine"),
  component: Mine,
})

function Mine() {
  const me = useMe()
  const d = Route.useLoaderData()
  const refresh = useRefresh()
  const [fresh, setFresh] = useState<{ name: string; token: string } | null>(null)
  useEffect(() => {
    // 去第三方授权是在另一个页面做的，回来时要看到新的状态
    const back = () => document.hidden || refresh()
    document.addEventListener("visibilitychange", back)
    return () => document.removeEventListener("visibilitychange", back)
  }, [refresh])
  const create = async () => {
    const yes = await ask({
      title: "创建访问令牌",
      action: "创建",
      text: "用于不支持 OAuth 登录的客户端或脚本。令牌代表你的身份，请不要提供给他人。",
      fields: [
        { name: "name", label: "名称", required: true, placeholder: "我的脚本", hint: "显示在调用日志中。" },
        { name: "servers", label: "可访问的 MCP Server", placeholder: "全部", hint: `多个 MCP Server 用逗号分隔${d.servers.length ? `，例如 ${d.servers[0].slug}` : ""}。` },
        { name: "days", label: "有效期（天）", type: "number", value: "90", required: true, min: 1, max: 365, hint: "最多365天。" },
      ],
      submit: async (v) => {
        const { token } = await call<{ token: string }>("POST", "/tokens", { name: v.name, servers: v.servers.split(/[,，\s]+/).filter(Boolean), days: Number(v.days) })
        setFresh({ token, name: v.name })
      },
    })
    if (yes) await refresh()
  }
  const revoke = async (t: Token) => {
    if (!(await ask({ title: `吊销"${t.name}"？`, text: "吊销后，使用该令牌的客户端将在30秒内失去访问权限。", action: "吊销", danger: true, submit: () => call("DELETE", "/tokens/" + t.id) }))) return
    done("已吊销")
    await refresh()
  }
  const disconnect = async (c: Connection) => {
    if (!(await ask({ title: `撤销"${c.name}"的授权？`, text: "撤销后，再次调用时需重新授权。", action: "撤销", danger: true, submit: () => call("DELETE", "/connections/" + c.id) }))) return
    done("已撤销授权")
    await refresh()
  }
  const password = async () => {
    const yes = await ask({
      title: "修改密码",
      action: "修改",
      text: "修改后，其他会话将失效，需重新登录。",
      fields: [
        { name: "old", label: "当前密码", type: "password", required: true, autoComplete: "current-password" },
        { name: "new", label: "新密码", type: "password", required: true, minLength: 10, autoComplete: "new-password", hint: "至少10个字符。" },
      ],
      submit: (v) => call("POST", "/me/password", { old: v.old, new: v.new }),
    })
    if (yes) done("已修改")
  }
  const scope = (t: Token) => {
    if (t.resource && !t.resource.startsWith(me.baseURL + "/agents/")) return t.resource
    return t.servers?.length ? t.servers.join("、") : "全部"
  }
  return (
    <Page
      title="个人中心"
      tags={<Muted>当前账号：{me.user.name}</Muted>}
      actions={
        me.user.local && (
          <Button variant="outline" onClick={password}>
            修改密码
          </Button>
        )
      }
    >
      {fresh && (
        <Once title={`"${fresh.name}"的令牌`} text={fresh.token}>
          请求时，通过以下请求头传递令牌：<code>Authorization: Bearer 令牌</code>
        </Once>
      )}
      <Panel title="可调用的工具">
        {d.servers.length ? (
          <ul className="divide-y">
            {d.servers.map((g) => (
              <GroupItem key={g.slug} g={g} />
            ))}
            <li className="p-3 text-xs text-muted-foreground">
              也可以连接聚合端点 <code>{me.baseURL}/{me.discover}/mcp</code>，按需检索以上全部工具。
            </li>
          </ul>
        ) : (
          <Nothing>暂无可调用的工具，请联系管理员配置访问策略。</Nothing>
        )}
      </Panel>
      <Panel
        title="访问令牌和已授权的客户端"
        side={
          <Button size="sm" variant="outline" onClick={create}>
            创建令牌
          </Button>
        }
      >
        {d.tokens.length ? (
          <Grid head={["名称", "类型@sm", "访问范围@md", "上次使用@md", "有效期至", ""]}>
            {d.tokens.map((t) => (
              <Row key={t.id}>
                <Cell className="text-strong" title={t.name}>{t.name}</Cell>
                <Cell from="sm" className="text-muted-foreground">{t.kind === "personal" ? "访问令牌" : "OAuth 授权"}</Cell>
                <Cell fill from="md" title={scope(t)}>{scope(t)}</Cell>
                <Cell from="md" className="text-muted-foreground">
                  <Time at={t.usedAt} none="从未使用" />
                </Cell>
                <Cell className="text-muted-foreground">
                  <Time at={t.expiresAt} />
                </Cell>
                <Actions>
                  <Act size="sm" variant="outline" run={() => revoke(t)}>
                    吊销
                  </Act>
                </Actions>
              </Row>
            ))}
          </Grid>
        ) : (
          <Nothing>暂无访问令牌。支持 OAuth 的客户端无需创建令牌，配置端点后登录即可。</Nothing>
        )}
      </Panel>
      {d.connections.length > 0 && (
        <Panel title="第三方服务授权">
          <Grid head={["服务", "目标主机@sm", "授权时间@md", "状态", ""]}>
            {d.connections.map((c) => (
              <Row key={c.id}>
                <Cell className="text-strong" title={c.name}>{c.name}</Cell>
                <Cell fill from="sm" className="text-muted-foreground" title={c.hosts.join("、")}>{c.hosts.join("、")}</Cell>
                <Cell from="md" className="text-muted-foreground">
                  <Time at={c.connectedAt} />
                </Cell>
                <Cell>{c.connectedAt ? <Tag kind="good">已授权</Tag> : <Tag>未授权</Tag>}</Cell>
                <Actions>
                  <Button size="sm" variant="outline" onClick={() => connect(c.id)}>
                    {c.connectedAt ? "重新授权" : "前往授权"}
                  </Button>
                  {c.connectedAt && (
                    <Act size="sm" variant="outline" run={() => disconnect(c)}>
                      撤销
                    </Act>
                  )}
                </Actions>
              </Row>
            ))}
          </Grid>
        </Panel>
      )}
    </Page>
  )
}

function GroupItem({ g }: { g: MyGroup }) {
  const [open, setOpen] = useState(false)
  return (
    <li>
      <div className="flex min-h-11 items-center gap-3 py-1.5 pr-3 pl-3 hover:bg-muted/50">
        <span className="min-w-0 flex-1 truncate font-medium sm:flex-none sm:basis-1/4" title={g.slug}>
          {g.slug}
        </span>
        <span className="hidden min-w-0 flex-1 text-muted-foreground sm:block">
          <Code text={g.url} />
        </span>
        <Button size="sm" variant="ghost" aria-expanded={open} onClick={() => setOpen(!open)}>
          {count(g.tools.length)}个工具
          <ChevronRightIcon className={cn("transition-transform", open && "rotate-90")} aria-hidden="true" />
        </Button>
      </div>
      {open && (
        <div className="flex flex-col gap-4 border-t bg-muted/30 p-3">
          <Copy label="在 Claude Code 中添加的命令" text={`claude mcp add --transport http ${g.slug} ${g.url}`} />
          <ul className="flex flex-col gap-1.5">
            {g.tools.map((t) => (
              <li key={t.name} className="flex min-w-0 items-center gap-3">
                <span className="flex min-w-0 shrink-0 items-center gap-1.5 sm:basis-1/4">
                  <code className="truncate" title={t.name}>
                    {t.name}
                  </code>
                  {t.write && <Rw write />}
                </span>
                <span className="min-w-0 flex-1 truncate text-muted-foreground" title={t.description}>
                  {t.description}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}
    </li>
  )
}
