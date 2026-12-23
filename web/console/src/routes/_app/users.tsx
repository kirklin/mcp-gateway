import { createFileRoute } from "@tanstack/react-router"

import { Act, Actions, Cell, Grid, Muted, Row, Some, Tag, Time } from "@/components/bits"
import { ask, done } from "@/components/dialogs"
import { Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { lines } from "@/lib/format"
import { need, useMe } from "@/lib/me"
import type { User } from "@/lib/types"
import { builtin, roleName } from "@/lib/words"

export const Route = createFileRoute("/_app/users")({
  beforeLoad: need("admin"),
  loader: () => get<User[]>("/users"),
  component: Users,
})

const roleHint = "多个角色用逗号分隔。admin 为管理员，editor 为编辑者，viewer 为查看者。其他角色可自定义，用于访问策略。"
const rolesOf = (u: User) => [...new Set([...(u.roles ?? []), ...(u.claimRoles ?? [])])]

function Users() {
  const me = useMe()
  const list = Route.useLoaderData()
  const refresh = useRefresh()
  const create = async () => {
    const yes = await ask({
      title: "添加本地账号",
      action: "添加",
      text: me.company && "SSO 账号在首次登录时自动创建，无需手动添加。",
      fields: [
        { name: "name", label: "用户名", required: true },
        { name: "password", label: "初始密码", type: "password", required: true, minLength: 10, autoComplete: "new-password", hint: "至少10个字符。请提醒该用户登录后修改密码。" },
        { name: "roles", label: "角色", placeholder: "viewer", hint: roleHint },
      ],
      submit: (v) => call("POST", "/users", { name: v.name, password: v.password, roles: lines(v.roles) }),
    })
    if (!yes) return
    done("已添加")
    await refresh()
  }
  const edit = async (u: User) => {
    const yes = await ask({
      title: `修改"${u.name}"的角色`,
      action: "保存",
      text: !!u.claimRoles?.length && `企业 IdP 分配的角色：${u.claimRoles.map(roleName).join("、")}。如需修改，请在企业 IdP 中调整。`,
      fields: [{ name: "roles", label: "角色", value: (u.roles ?? []).join(", "), hint: roleHint }],
      submit: (v) => call("PUT", "/users/" + u.id, { roles: lines(v.roles), disabled: u.disabled }),
    })
    if (!yes) return
    done("已保存，立即生效")
    await refresh()
  }
  const reset = async (u: User) => {
    const yes = await ask({
      title: `重置"${u.name}"的密码`,
      action: "重置",
      text: "重置后，该用户的会话将失效，需重新登录。",
      fields: [{ name: "password", label: "新密码", type: "password", required: true, minLength: 10, autoComplete: "new-password" }],
      submit: (v) => call("POST", `/users/${u.id}/password`, { password: v.password }),
    })
    if (yes) done("已重置")
  }
  const toggle = async (u: User) => {
    const set = () => call("PUT", "/users/" + u.id, { roles: u.roles ?? [], disabled: !u.disabled })
    if (u.disabled) await set()
    else if (!(await ask({ title: `停用"${u.name}"？`, text: "停用后，该用户的会话和全部令牌将立即失效。", action: "停用", danger: true, submit: set }))) return
    done(u.disabled ? "已启用" : "已停用")
    await refresh()
  }
  const approve = async (u: User) => {
    const yes = await ask({
      title: `通过"${u.name}"的注册申请`,
      action: "通过",
      text: `姓名和部门：${u.note}。请先确认是本人申请。`,
      fields: [{ name: "roles", label: "角色", placeholder: "普通用户", hint: "不填写时为普通用户，仅可使用个人中心和调用日志。" + roleHint }],
      submit: (v) => call("POST", `/users/${u.id}/approve`, { roles: lines(v.roles) }),
    })
    if (!yes) return
    done("已通过")
    await refresh()
  }
  const reject = async (u: User) => {
    const yes = await ask({ title: `驳回"${u.name}"的注册申请？`, text: "驳回后，该申请将被删除。对方可重新注册。", action: "驳回", danger: true, submit: () => call("POST", `/users/${u.id}/reject`) })
    if (!yes) return
    done("已驳回")
    await refresh()
  }
  return (
    <Page title="用户" text="管理员拥有全部权限。编辑者可以修改上游服务、工具和 MCP Server，但不能审核和发布。查看者仅有只读权限。" actions={<Button onClick={create}>添加账号</Button>}>
      <Panel>
        <Some rows={list} step={100}>
          {(rows) => (
            <Grid head={["用户名", "姓名和部门@lg", "类型@md", "角色", "上次登录@md", "状态@sm", ""]}>
              {rows.map((u) => (
                <Row key={u.id}>
                  <Cell className="text-strong" title={u.name}>{u.name}</Cell>
                  <Cell from="lg" className="max-w-48 truncate text-muted-foreground" title={u.note}>{u.note || "—"}</Cell>
                  <Cell from="md" className="text-muted-foreground">{u.local ? "本地账号" : "SSO 账号"}</Cell>
                  <Cell fill>
                    <span className="inline-flex gap-1">
                      {rolesOf(u).map((r) => (
                        <Tag key={r} kind={builtin(r) ? "info" : "plain"}>
                          {roleName(r)}
                        </Tag>
                      ))}
                      {!rolesOf(u).length && <Muted>无</Muted>}
                    </span>
                  </Cell>
                  <Cell from="md" className="text-muted-foreground">
                    <Time at={u.lastLoginAt} none="从未登录" />
                  </Cell>
                  <Cell from="sm">{u.pending ? <Tag kind="info">待审核</Tag> : u.disabled ? <Tag kind="bad">已停用</Tag> : <Tag kind="good">正常</Tag>}</Cell>
                  {u.pending ? (
                    <Actions>
                      <Button size="sm" onClick={() => approve(u)}>
                        通过
                      </Button>
                      <Button size="sm" variant="outline" onClick={() => reject(u)}>
                        驳回
                      </Button>
                    </Actions>
                  ) : (
                    <Actions>
                      <Button size="sm" variant="outline" onClick={() => edit(u)}>
                        修改角色
                      </Button>
                      {u.local && (
                        <Button size="sm" variant="outline" onClick={() => reset(u)}>
                          重置密码
                        </Button>
                      )}
                      {u.name !== me.user.name && (
                        <Act size="sm" variant="outline" run={() => toggle(u)}>
                          {u.disabled ? "启用" : "停用"}
                        </Act>
                      )}
                    </Actions>
                  )}
                </Row>
              ))}
            </Grid>
          )}
        </Some>
      </Panel>
    </Page>
  )
}
