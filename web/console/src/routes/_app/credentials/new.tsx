import { createFileRoute } from "@tanstack/react-router"

import { CredentialForm } from "@/components/credential-form"
import { Page } from "@/components/page"
import { need } from "@/lib/me"

export const Route = createFileRoute("/_app/credentials/new")({
  beforeLoad: need("admin"),
  component: () => (
    <Page title="添加凭证" narrow>
      <CredentialForm />
    </Page>
  ),
})
