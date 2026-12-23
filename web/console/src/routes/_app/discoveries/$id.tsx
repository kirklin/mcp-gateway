import { Link, createFileRoute, notFound } from "@tanstack/react-router"
import { useEffect, useState } from "react"

import { Act, Bullets, Copy, Facts, Notice, Small, Tag, Time } from "@/components/bits"
import { DiscoveryForm } from "@/components/discovery-form"
import { ask, done } from "@/components/dialogs"
import { Once } from "@/components/once"
import { Nothing, Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { count } from "@/lib/format"
import { need, useMe } from "@/lib/me"
import { takeSecret } from "@/lib/secret"
import type { Credential, Discovery } from "@/lib/types"
import { everyText, finderName, ownerNames } from "@/lib/words"

export const Route = createFileRoute("/_app/discoveries/$id")({
  beforeLoad: need("view"),
  loader: async ({ params }) => {
    const [all, creds] = await Promise.all([get<Discovery[]>("/discoveries"), get<Credential[]>("/credentials")])
    const d = all.find((d) => String(d.id) === params.id)
    if (!d) throw notFound()
    return { d, creds }
  },
  notFoundComponent: () => <Nothing action={<Button variant="outline" render={<Link to="/discoveries" />}>返回列表</Button>}>该发现源不存在</Nothing>,
  component: DiscoveryPage,
})

function DiscoveryPage() {
  const me = useMe()
  const { d, creds } = Route.useLoaderData()
  const navigate = Route.useNavigate()
  const refresh = useRefresh()
  const [token, setToken] = useState("")
  useEffect(() => setToken(takeSecret("discovery/" + d.id)), [d.id])
  const path = "/discoveries/" + d.id
  const register = d.kind === "register"
  const check = async () => {
    const now = await call<Discovery>("POST", path + "/check")
    await refresh()
    if (now.error) throw new Error(`同步失败：${now.error}。`)
    done(now.new ? `发现${count(now.found)}个服务，${count(now.new)}个待添加` : `发现${count(now.found)}个服务，暂无待添加`)
  }
  const rotate = async () => {
    const yes = await ask({ title: "轮换注册令牌？", text: "轮换后，旧令牌在24小时内仍有效，请在此期间完成替换。", action: "轮换", submit: async () => setToken((await call<{ token: string }>("POST", path + "/token")).token) })
    if (yes) await refresh()
  }
  const remove = async () => {
    const yes = await ask({ title: `删除"${d.name}"？`, text: "删除后，将不再从该发现源同步服务。已添加的上游服务不受影响。", action: "删除", danger: true, submit: () => call("DELETE", path) })
    if (!yes) return
    done("已删除")
    await navigate({ to: "/discoveries" })
  }
  return (
    <Page
      title={d.name}
      tags={d.failures ? <Tag kind="bad">连续{d.failures}次同步失败</Tag> : <Tag kind="good">正常</Tag>}
      actions={
        <>
          <Button variant="outline" render={<Link to="/discoveries" search={{ from: String(d.id) }} />}>
            查看服务
          </Button>
          {me.can.admin && (
            <>
              {register ? (
                <Act variant="outline" run={rotate}>
                  轮换令牌
                </Act>
              ) : (
                <Act variant="outline" run={check}>
                  立即同步
                </Act>
              )}
              <Act variant="danger" run={remove}>
                删除
              </Act>
            </>
          )}
        </>
      }
    >
      {token && <Once title="注册令牌" text={token} />}
      {d.oldUntil && new Date(d.oldUntil) > new Date() && (
        <Notice kind="warn">
          <span>
            旧令牌有效期至
            <Time at={d.oldUntil} exact />。
          </span>
        </Notice>
      )}
      {d.failures > 0 && (
        <Notice kind="bad">
          连续{d.failures}次同步失败：{d.error}。已添加的上游服务不受影响。
        </Notice>
      )}
      {d.missing > 0 && (
        <Notice kind="warn">
          <span>
            {count(d.missing)}个已添加的上游服务已从发现源中移除，
            <Link to="/discoveries" search={{ from: String(d.id), state: "changed" }} className="link">
              前往查看
            </Link>
            。
          </span>
        </Notice>
      )}
      {d.skipped.length > 0 && (
        <Notice>
          <details>
            <summary>{count(d.skipped.length)}项无法解析</summary>
            <Bullets items={d.skipped} className="mt-1.5 text-xs" />
          </details>
        </Notice>
      )}
      <Panel title="基本信息" pad>
        <Facts
          list={[
            ["类型", finderName(me, d.kind)],
            ["地址", d.url],
            ["命名空间", d.namespaces.join("、")],
            [
              "服务",
              <Link to="/discoveries" search={{ from: String(d.id), state: "added" }} className="link">
                {count(d.found)}个
              </Link>,
            ],
            [
              "待添加",
              d.new ? (
                <Link to="/discoveries" search={{ from: String(d.id) }} className="link">
                  {count(d.new)}个
                </Link>
              ) : (
                "无"
              ),
            ],
            ["自动添加", d.auto ? "已开启" : "已关闭"],
            ["负责人", ownerNames(d.owners) || "未设置"],
            [register ? "上次注册" : "上次同步", <Time at={d.checkedAt} none={register ? "暂无注册" : "尚未同步"} exact />],
            ["同步周期", !register && everyText(d.everyMinutes)],
            ["添加时间", <><Time at={d.createdAt} exact />，{d.createdBy}</>],
          ]}
        />
      </Panel>
      {register && <Report every={d.everyMinutes} />}
      {me.can.admin && (
        <DiscoveryForm
          key={d.id}
          old={d}
          creds={creds}
          saved={async () => {
            done("已保存")
            await refresh()
          }}
        />
      )}
    </Page>
  )
}

function Report({ every }: { every: number }) {
  const me = useMe()
  const seconds = Math.max(20, every * 20) // 期限内报三次，偶尔漏一次也不要紧，和 control.Report 返回的一致
  const body = JSON.stringify({ name: "orders", url: "http://orders.internal:8080/openapi.json", owners: ["zhangsan"], description: "订单和退款" })
  return (
    <Panel title="注册方式" pad>
      <p>服务启动后，每{seconds % 60 ? `${seconds}秒` : `${seconds / 60}分钟`}发送一次注册请求：</p>
      <Copy label="命令" text={`curl ${me.baseURL}/api/register \\\n  -H "Authorization: Bearer $TOKEN" \\\n  -H "Content-Type: application/json" \\\n  -d '${body}'`} />
      <Small>仅 url 为必填项。$TOKEN 为注册令牌。</Small>
    </Panel>
  )
}
