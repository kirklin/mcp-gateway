import { Link, createFileRoute, notFound } from "@tanstack/react-router"

import { Act, Facts, Notice, Tag, Time } from "@/components/bits"
import { ask, done } from "@/components/dialogs"
import { Nothing, Page, Panel } from "@/components/page"
import { Notes, SourceForm } from "@/components/source-form"
import { Button } from "@/components/ui/button"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { count } from "@/lib/format"
import { need, useMe } from "@/lib/me"
import type { Credential, Source } from "@/lib/types"
import { everyText, isOwner, ownerNames, protocolName } from "@/lib/words"

export const Route = createFileRoute("/_app/sources/$id")({
  beforeLoad: need("view"),
  loader: async ({ params }) => {
    const [all, creds] = await Promise.all([get<Source[]>("/sources"), get<Credential[]>("/credentials")])
    const source = all.find((s) => String(s.id) === params.id)
    if (!source) throw notFound()
    return { source, creds }
  },
  notFoundComponent: () => <Nothing action={<Button variant="outline" render={<Link to="/sources" />}>返回列表</Button>}>该上游服务不存在</Nothing>,
  component: SourceEdit,
})

function SourceEdit() {
  const me = useMe()
  const { source: s, creds } = Route.useLoaderData()
  const navigate = Route.useNavigate()
  const refresh = useRefresh()
  const can = me.can.edit || isOwner(me, s.owners)
  const id = String(s.id)
  const check = async () => {
    const { changes } = await call<{ changes: number }>("POST", `/sources/${id}/check`)
    done(changes ? `同步完成，${changes}处变更待审核` : "同步完成，暂无变更")
    await refresh()
  }
  const remove = async () => {
    const yes = await ask({ title: `删除"${s.name}"？`, text: `删除后，该上游服务的${s.tools}个工具和审核记录将无法恢复。`, action: "删除", danger: true, submit: () => call("DELETE", "/sources/" + id) })
    if (!yes) return
    done("已删除")
    await navigate({ to: "/sources" })
  }
  return (
    <Page
      title={s.name}
      tags={s.failures ? <Tag kind="bad">连续{s.failures}次同步失败</Tag> : s.missingSince ? <Tag kind="warn">已从发现源移除</Tag> : <Tag kind="good">正常</Tag>}
      actions={
        <>
          <Button variant="outline" render={<Link to="/tools" search={{ source: id }} />}>
            查看工具
          </Button>
          {can && (
            <Act variant="outline" run={check}>
              立即同步
            </Act>
          )}
          {me.can.edit && (
            <Act variant="danger" run={remove}>
              删除
            </Act>
          )}
        </>
      }
    >
      {s.failures > 0 && (
        <Notice kind="bad">
          连续{s.failures}次同步失败：{s.error}。已通过审核的工具不受影响。
        </Notice>
      )}
      {s.missingSince && (
        <Notice kind="warn">
          <span>
            该上游服务已从"{s.foundIn}"中移除，检测时间：
            <Time at={s.missingSince} exact />。
          </span>
          <span>如该服务已停用，请先从 MCP Server 中移除其工具，发布后再删除。</span>
        </Notice>
      )}
      <Panel title="基本信息" pad>
        <Facts
          list={[
            ["地址", s.url || "已上传接口定义"],
            ["协议类型", protocolName(me, s.protocol)],
            ["凭证", creds.find((c) => c.id === s.credentialId)?.name ?? "不使用"],
            [
              "工具",
              <Link to="/tools" search={{ source: id }} className="link">
                {count(s.tools)}个
              </Link>,
            ],
            [
              "待审核",
              s.pending ? (
                <Link to="/review" search={{ source: id }} className="link">
                  {count(s.pending)}个
                </Link>
              ) : (
                "无"
              ),
            ],
            ["负责人", ownerNames(s.owners) || "未设置"],
            ["上次同步", <Time at={s.checkedAt} exact />],
            ["上次变更", <Time at={s.changedAt} exact />],
            ["下次同步", s.nextCheckAt ? <><Time at={s.nextCheckAt} />，{everyText(s.everyMinutes)}</> : "已关闭"],
            ["发现源", s.foundIn],
            ["添加时间", <><Time at={s.createdAt} exact />，{s.createdBy}</>],
          ]}
        />
      </Panel>
      <Notes skipped={s.skipped} auth={s.auth} />
      {can && <SourceForm key={id} source={s} creds={creds} saved={refresh} />}
    </Page>
  )
}
