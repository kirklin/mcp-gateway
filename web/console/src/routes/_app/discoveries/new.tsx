import { createFileRoute } from "@tanstack/react-router"

import { DiscoveryForm } from "@/components/discovery-form"
import { done } from "@/components/dialogs"
import { Page } from "@/components/page"
import { get } from "@/lib/api"
import { need } from "@/lib/me"
import { keepSecret } from "@/lib/secret"
import type { Credential } from "@/lib/types"

export const Route = createFileRoute("/_app/discoveries/new")({
  beforeLoad: need("admin"),
  loader: () => get<Credential[]>("/credentials"),
  component: DiscoveryNew,
})

function DiscoveryNew() {
  const creds = Route.useLoaderData()
  const navigate = Route.useNavigate()
  return (
    <Page title="添加发现源" narrow text="添加时会验证连通性，验证通过后才会保存。">
      <DiscoveryForm
        creds={creds}
        saved={async (id, token) => {
          keepSecret("discovery/" + id, token)
          done("已添加")
          await navigate(token ? { to: "/discoveries/$id", params: { id: String(id) } } : { to: "/discoveries" })
        }}
      />
    </Page>
  )
}
