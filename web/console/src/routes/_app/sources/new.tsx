import { createFileRoute } from "@tanstack/react-router"

import { Page } from "@/components/page"
import { Notice } from "@/components/bits"
import { SourceForm } from "@/components/source-form"
import { get } from "@/lib/api"
import { need, words } from "@/lib/me"
import type { Credential, Found } from "@/lib/types"

export const Route = createFileRoute("/_app/sources/new")({
  validateSearch: (s: Record<string, unknown>): { found?: string } => words("found")(s),
  beforeLoad: need("edit"),
  loaderDeps: ({ search }) => ({ found: search.found }),
  loader: async ({ deps }) => {
    const [creds, found] = await Promise.all([get<Credential[]>("/credentials"), deps.found ? get<Found[]>("/found") : []])
    return { creds, found: found.find((f) => String(f.id) === deps.found) }
  },
  component: SourceNew,
})

function SourceNew() {
  const { creds, found } = Route.useLoaderData()
  return (
    <Page title="添加上游服务" narrow text="预览生成的工具，确认后添加。">
      {found?.error && <Notice kind="warn">上次添加失败：{found.error}。</Notice>}
      <SourceForm key={found?.id} creds={creds} found={found} />
    </Page>
  )
}
