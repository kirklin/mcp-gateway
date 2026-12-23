import { Link, createFileRoute } from "@tanstack/react-router"
import { useState } from "react"

import { Cell, Facts, Grid, Notice, Row, Rw, Small, Some, Tag, Time } from "@/components/bits"
import { done } from "@/components/dialogs"
import { Area, Check, Form } from "@/components/form"
import { Page, Panel } from "@/components/page"
import { ReviewForm, Shape, ToolState, type Pending } from "@/components/review"
import { Button } from "@/components/ui/button"
import { call, get } from "@/lib/api"
import { useRefresh } from "@/lib/data"
import { tidy } from "@/lib/format"
import { need, useMe } from "@/lib/me"
import type { Revision, ToolDetail } from "@/lib/types"
import { isOwner, ownerNames, protocolName, type Kind } from "@/lib/words"

export const Route = createFileRoute("/_app/tools/$id")({
  beforeLoad: need("view"),
  loader: ({ params }) => get<ToolDetail>("/tools/" + params.id),
  component: ToolPage,
})

const results: Record<Revision["status"], [string, Kind]> = { pending: ["待审核", "info"], approved: ["已通过", "good"], rejected: ["已驳回", "bad"], superseded: ["已被取代", "plain"] }

function ToolPage() {
  const me = useMe()
  const d = Route.useLoaderData()
  const refresh = useRefresh()
  const can = me.can.admin || isOwner(me, d.owners)
  const edit = me.can.edit || isOwner(me, d.owners)
  return (
    <Page title={d.name} tags={<ToolState t={d} />} actions={<Button variant="outline" render={<Link to="/calls" search={{ tool: d.name }} />}>调用日志</Button>}>
      {d.removedAt && (
        <Notice kind="warn">
          <span>上游接口定义中已移除该接口，下次发布时将从 MCP Server 中移除。</span>
          <span className="text-xs">
            检测时间：
            <Time at={d.removedAt} exact />
          </span>
        </Notice>
      )}
      <Panel title="基本信息" pad>
        <Facts
          list={[
            [
              "上游服务",
              <Link to="/sources/$id" params={{ id: String(d.sourceId) }} className="link">
                {d.source}
              </Link>,
            ],
            ["接口", <code>{d.key}</code>],
            ["协议类型", protocolName(me, d.protocol)],
            ["类型", <Rw write={d.write} />],
            ["目标主机", (d.current ?? d.next)?.host && <code>{(d.current ?? d.next)?.host}</code>],
            ["MCP Server", d.servers.join("、") || "未加入"],
            ["负责人", ownerNames(d.owners) || "未设置"],
          ]}
        />
      </Panel>
      {d.next && (
        <Panel title="待审核" pad>
          <ReviewForm d={d as Pending} can={can} done={refresh} />
        </Panel>
      )}
      {d.current && (
        <Panel title="已通过的版本" pad>
          <Approved key={d.current.id} id={d.id} r={d.current} edit={edit && !d.next && !d.removedAt} />
          <Shape r={d.current} />
        </Panel>
      )}
      <Panel title="历史记录">
        <Some rows={d.history}>
          {(rows) => (
            <Grid head={["时间", "变更来源@sm", "提交人@lg", "结果", "审核人@md", "审核备注@xl", "描述@md"]}>
              {rows.map((r) => (
                <Row key={r.id}>
                  <Cell className="text-muted-foreground">
                    <Time at={r.createdAt} exact />
                  </Cell>
                  <Cell from="sm">{r.origin === "import" ? "上游变更" : "手动修改"}</Cell>
                  <Cell from="lg">{r.editedBy || "—"}</Cell>
                  <Cell>
                    <Tag kind={results[r.status][1]}>{results[r.status][0]}</Tag>
                  </Cell>
                  <Cell from="md">{r.reviewedBy || "—"}</Cell>
                  <Cell from="xl" title={r.reviewNote}>{r.reviewNote || "—"}</Cell>
                  <Cell fill from="md" className="text-muted-foreground" title={r.description}>{r.description || "—"}</Cell>
                </Row>
              ))}
            </Grid>
          )}
        </Some>
      </Panel>
    </Page>
  )
}

function Approved({ id, r, edit }: { id: number; r: Revision; edit: boolean }) {
  const refresh = useRefresh()
  const [on, setOn] = useState(false)
  const [text, setText] = useState(r.description)
  const [write, setWrite] = useState(r.write)
  if (!on) {
    return (
      <div className="flex flex-col items-start gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Rw write={r.write} />
          <Small>
            <Time at={r.reviewedAt} />由{r.reviewedBy}通过
          </Small>
        </div>
        <p className="break-words whitespace-pre-wrap">{r.description}</p>
        {edit && (
          <Button variant="outline" onClick={() => setOn(true)}>
            编辑
          </Button>
        )}
      </div>
    )
  }
  const save = async () => {
    if (tidy(text) !== r.description || write !== r.write) {
      await call("PUT", "/tools/" + id, { description: text, write })
      done("已保存，待审核")
      await refresh()
    }
    setOn(false)
  }
  return (
    <Form
      submit={save}
      extra={
        <Button type="button" variant="outline" onClick={() => setOn(false)}>
          取消
        </Button>
      }
    >
      <Area label="工具描述" value={text} set={setText} hint="修改后，需重新审核并发布才能生效。" />
      <Check label="写操作" value={write} set={setWrite} />
    </Form>
  )
}
