import { createFileRoute } from "@tanstack/react-router"
import { useState } from "react"

import { Act, Actions, Cell, Grid, Muted, Notice, Row, Rw, Small, Some, Tag, Time } from "@/components/bits"
import { ask, done } from "@/components/dialogs"
import { Choose, Cols, Form, Search, Text, useFields } from "@/components/form"
import { Nothing, Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { need, useMe } from "@/lib/me"
import type { Agent, Group, Policy, Verdict } from "@/lib/types"
import { effects, roleNames, ruleText } from "@/lib/words"

export const Route = createFileRoute("/_app/policies")({
  beforeLoad: need("view"),
  loader: async () => {
    const [rules, groups, agents] = await Promise.all([get<Policy[]>("/policies"), get<Group[]>("/servers"), get<Agent[]>("/agents")])
    return { rules, groups, agents }
  },
  component: Policies,
})

function Policies() {
  const me = useMe()
  const { rules, groups, agents } = Route.useLoaderData()
  const refresh = useRefresh()
  const [adding, setAdding] = useState(false)
  const add = me.can.admin && <Button onClick={() => setAdding(true)}>创建策略</Button>
  const remove = async (p: Policy) => {
    const yes = await ask({ title: "删除该策略？", body: <p>{ruleText(p)}</p>, text: "删除后立即生效。", action: "删除", danger: true, submit: () => call("DELETE", "/policies/" + p.id) })
    if (!yes) return
    done("已删除")
    await refresh()
  }
  return (
    <Page title="访问策略" text="默认拒绝，仅策略允许的调用可以执行。允许与拒绝冲突时，拒绝优先。修改后立即生效，无需发布。" actions={add}>
      <Panel>
        {rules.length ? (
          <Some rows={rules} step={100}>
            {(rows) => (
              <Grid head={["编号@sm", "效果", "规则", "备注@lg", "创建人@md", "创建时间@md", ""]}>
                {rows.map((p) => (
                  <Row key={p.id}>
                    <Cell from="sm" className="text-muted-foreground tabular-nums">{p.id}</Cell>
                    <Cell>
                      <Tag kind={p.effect === "allow" ? "good" : "bad"}>{effects[p.effect]}</Tag>
                    </Cell>
                    <Cell fill title={ruleText(p)}>{ruleText(p).slice(2)}</Cell>
                    <Cell from="lg" className="text-muted-foreground" title={p.note}>{p.note || "—"}</Cell>
                    <Cell from="md">{p.createdBy}</Cell>
                    <Cell from="md" className="text-muted-foreground">
                      <Time at={p.createdAt} />
                    </Cell>
                    <Actions>
                      {me.can.admin && (
                        <Act size="sm" variant="outline" run={() => remove(p)}>
                          删除
                        </Act>
                      )}
                    </Actions>
                  </Row>
                ))}
              </Grid>
            )}
          </Some>
        ) : (
          <Nothing action={add}>暂无策略，默认拒绝全部调用</Nothing>
        )}
      </Panel>
      <Tester agents={agents} />
      <NewPolicy open={adding} close={() => setAdding(false)} groups={groups} agents={agents} />
    </Page>
  )
}

const kinds: [string, string][] = [["role", "指定角色"], ["user", "指定用户"], ["*", "所有用户"], ["agent", "智能体（机器身份）"]]

function NewPolicy({ open, close, ...lists }: { open: boolean; close: () => void; groups: Group[]; agents: Agent[] }) {
  return (
    <Sheet open={open} onOpenChange={(v) => !v && close()} closeOnOutsidePress={false}>
      <SheetContent className="gap-0 overflow-y-auto data-[side=right]:w-full data-[side=right]:sm:max-w-xl">
        <SheetHeader className="border-b p-4 pr-12">
          <SheetTitle className="text-sm font-semibold">创建策略</SheetTitle>
          <SheetDescription>创建后立即生效。</SheetDescription>
        </SheetHeader>
        <div className="p-4">
          <PolicyForm close={close} {...lists} />
        </div>
      </SheetContent>
    </Sheet>
  )
}

function PolicyForm({ groups, agents, close }: { groups: Group[]; agents: Agent[]; close: () => void }) {
  const refresh = useRefresh()
  const { v, bind } = useFields({ kind: "role", name: "", agent: "", alone: null as string | null, server: null as string | null, tool: "", access: "all" as Policy["access"], effect: "allow" as Policy["effect"], note: "" })
  const alone = v.kind === "agent"
  const named = v.kind === "role" || v.kind === "user"
  const rule = {
    subject: named ? `${v.kind}:${v.name.trim()}` : v.kind,
    agent: alone ? "@" + (v.alone ?? "*") : v.agent.trim() || "*",
    server: v.server ?? "*",
    tool: v.tool.trim() || "*",
    access: v.access,
    effect: v.effect,
    note: v.note,
  }
  const save = async () => {
    await call("POST", "/policies", rule)
    done("已创建")
    close()
    await refresh()
  }
  return (
    <Form submit={save} action="创建">
      <Cols>
        <Choose label="主体" options={kinds} {...bind("kind")} />
        {named && <Text code required label={v.kind === "role" ? "角色名" : "用户名"} placeholder={v.kind === "role" ? "team-orders" : "zhangsan"} {...bind("name")} />}
        {alone && <Search label="智能体" none="全部已注册的智能体" options={agents.map((a) => [a.id, "@" + a.id])} hint="适用于没有用户上下文的场景，例如定时任务。" {...bind("alone")} />}
        <Choose label="效果" options={[["allow", "允许"], ["deny", "拒绝"]]} {...bind("effect")} />
      </Cols>
      <Cols>
        <Search label="MCP Server" none="全部" options={groups.map((g) => [g.slug, g.slug])} {...bind("server")} />
        <Text code label="工具" placeholder="全部" hint="支持通配符 *，例如 get_*。" {...bind("tool")} />
        <Choose label="读写类型" options={[["all", "全部"], ["read", "只读"], ["write", "写操作"]]} {...bind("access")} />
        {!alone && <Text code label="客户端" placeholder="全部" hint="已注册的智能体填写 @名称。其他客户端名称为自行声明，未经认证，仅可用于收窄范围。" {...bind("agent")} />}
      </Cols>
      <Text label="备注" placeholder="选填" {...bind("note")} />
      {(!named || v.name.trim()) && (
        <Notice>
          <span>策略预览：{ruleText(rule)}</span>
          {v.kind === "*" && v.effect === "allow" && <span>不包含机器身份，需单独为智能体创建策略。</span>}
        </Notice>
      )}
    </Form>
  )
}

function Tester({ agents }: { agents: Agent[] }) {
  const { v, bind } = useFields({ user: "", agent: "" })
  const [out, setOut] = useState<{ roles: string[] | null; tools: Verdict[] } | null>(null)
  return (
    <Panel title="权限测试" pad>
      <Form action="测试" submit={async () => setOut(await call("POST", "/policies/test", v))}>
        <Cols>
          <Text code label="用户名" hint="留空则测试智能体的机器身份。" {...bind("user")} />
          <Text code label="客户端" placeholder={agents.length ? "@" + agents[0].id : "选填"} hint="已注册的智能体填写 @名称。" {...bind("agent")} />
        </Cols>
      </Form>
      {out && (
        <div className="flex flex-col gap-2">
          {out.roles && <Small>角色：{roleNames(out.roles)}</Small>}
          {out.tools.length ? (
            <div className="overflow-hidden rounded-md border">
              <Some rows={out.tools}>
                {(rows) => (
                  <Grid head={["MCP Server@sm", "工具", "类型", "结果", "命中策略"]}>
                    {rows.map((t) => (
                      <Row key={t.server + "/" + t.tool}>
                        <Cell from="sm" className="text-muted-foreground">{t.server}</Cell>
                        <Cell fill title={t.tool}>
                          <code>{t.tool}</code>
                        </Cell>
                        <Cell>
                          <Rw write={t.write} />
                        </Cell>
                        <Cell>
                          <Tag kind={t.allowed ? "good" : "bad"}>{t.allowed ? "允许" : "拒绝"}</Tag>
                        </Cell>
                        <Cell>{t.rule ? `策略${t.rule}` : <Muted>未命中，默认拒绝</Muted>}</Cell>
                      </Row>
                    ))}
                  </Grid>
                )}
              </Some>
            </div>
          ) : (
            <p className="text-muted-foreground">暂未发布工具</p>
          )}
        </div>
      )}
    </Panel>
  )
}
