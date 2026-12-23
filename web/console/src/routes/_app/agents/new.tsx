import { createFileRoute } from "@tanstack/react-router"

import { AgentForm } from "@/components/agent-form"
import { done } from "@/components/dialogs"
import { Page } from "@/components/page"
import { need } from "@/lib/me"
import { keepSecret } from "@/lib/secret"

export const Route = createFileRoute("/_app/agents/new")({
  beforeLoad: need("admin"),
  component: AgentNew,
})

function AgentNew() {
  const navigate = Route.useNavigate()
  return (
    <Page title="注册智能体" narrow>
      <AgentForm
        saved={async (id, secret) => {
          keepSecret(id, secret)
          done("已注册")
          await navigate({ to: "/agents/$id", params: { id } })
        }}
      />
    </Page>
  )
}
