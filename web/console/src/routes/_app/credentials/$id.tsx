import { Link, createFileRoute, notFound } from "@tanstack/react-router"

import { Act, Tag } from "@/components/bits"
import { CredentialForm } from "@/components/credential-form"
import { ask, done } from "@/components/dialogs"
import { Nothing, Page } from "@/components/page"
import { Button } from "@/components/ui/button"
import { call, get } from "@/lib/api"
import { need } from "@/lib/me"
import type { Credential } from "@/lib/types"
import { credentialKinds } from "@/lib/words"

export const Route = createFileRoute("/_app/credentials/$id")({
  beforeLoad: need("admin"),
  loader: async ({ params }) => {
    const c = (await get<Credential[]>("/credentials")).find((c) => String(c.id) === params.id)
    if (!c) throw notFound()
    return c
  },
  notFoundComponent: () => <Nothing action={<Button variant="outline" render={<Link to="/credentials" />}>返回列表</Button>}>该凭证不存在</Nothing>,
  component: CredentialPage,
})

function CredentialPage() {
  const c = Route.useLoaderData()
  const navigate = Route.useNavigate()
  const remove = async () => {
    const yes = await ask({ title: `删除"${c.name}"？`, text: c.kind === "user" ? "删除后，所有用户的授权将失效。" : "删除后，密钥将无法恢复。", action: "删除", danger: true, submit: () => call("DELETE", "/credentials/" + c.id) })
    if (!yes) return
    done("已删除")
    await navigate({ to: "/credentials" })
  }
  return (
    <Page
      title={c.name}
      narrow
      tags={<Tag>{credentialKinds[c.kind]?.[0]}</Tag>}
      actions={
        <Act variant="danger" run={remove}>
          删除
        </Act>
      }
    >
      <CredentialForm key={c.id} old={c} />
    </Page>
  )
}
