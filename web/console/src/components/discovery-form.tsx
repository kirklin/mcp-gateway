import { Link } from "@tanstack/react-router"

import { Area, Check, Choose, Cols, Form, Owners, Radios, Search, Text, useFields } from "@/components/form"
import { Panel } from "@/components/page"
import { call } from "@/lib/api"
import { lines } from "@/lib/format"
import { useMe } from "@/lib/me"
import type { Credential, Discovery } from "@/lib/types"
import { everyText, spanText } from "@/lib/words"

const every = [1, 5, 15, 60, 360, 1440]

// saved 收到的 token 是注册令牌，只有添加「由服务主动上报」时才有，仅此一次。
export function DiscoveryForm({ old, creds, saved }: { old?: Discovery; creds: Credential[]; saved: (id: number, token: string) => unknown }) {
  const me = useMe()
  const { v, bind } = useFields({
    kind: old?.kind ?? me.finders[0].id,
    name: old?.name ?? "",
    url: old?.url ?? "",
    namespaces: (old?.namespaces ?? []).join("\n"),
    credentialId: old?.credentialId ?? null,
    useCredential: old?.useCredential ?? null,
    owners: (old?.owners ?? []).join("\n"),
    trustOwners: old?.trustOwners ?? false,
    auto: old?.auto ?? false,
    grouped: old?.grouped ?? false,
    everyMinutes: old?.everyMinutes ?? 5,
  })
  const finder = me.finders.find((f) => f.id === v.kind) ?? me.finders[0]
  const shared = creds.filter((c) => c.kind !== "user") // 要用户各自授权的凭证，没有人在场时用不了
  const options = shared.map((c): [number, string] => [c.id, `${c.name}（仅限 ${c.hosts.join("、")}）`])
  const register = v.kind === "register"
  const save = async () => {
    const body = { ...v, name: v.name.trim() || finder.title, url: finder.urlHint ? v.url : "", namespaces: finder.namespaces ? lines(v.namespaces) : [], credentialId: finder.urlHint ? v.credentialId : null, owners: lines(v.owners), grouped: v.auto && v.grouped }
    const { id, token } = await call<{ id: number; token: string }>(old ? "PUT" : "POST", "/discoveries" + (old ? "/" + old.id : ""), body)
    await saved(id, token)
  }
  return (
    <Panel title={old && "设置"} pad>
      <Form submit={save} action={old ? "保存" : "添加"}>
        {!old && <Radios label="发现方式" options={me.finders.map((f) => [f.id, f.title, f.hint])} {...bind("kind")} />}
        <Text label="名称" placeholder={finder.title} hint="选填，显示在发现源列表中。" {...bind("name")} />
        {finder.urlHint && (
          <>
            <Text code required inputMode="url" label="服务目录地址" placeholder={finder.urlHint} {...bind("url")} />
            <Search label="访问目录的凭证" none="不使用" options={options} {...bind("credentialId")} />
          </>
        )}
        {finder.namespaces && <Area code rows={2} label="命名空间" placeholder="全部" hint="选填，每行一个。" {...bind("namespaces")} />}
        <Choose label={register ? "注册有效期（TTL）" : "同步间隔"} options={(every.includes(v.everyMinutes) ? every : [...every, v.everyMinutes]).map((m) => [m, register ? spanText(m) : everyText(m)])} hint={register && "超过该时间未收到心跳的服务，视为已移除。"} {...bind("everyMinutes")} />
        <Owners hint="负责人可以添加和审核发现的服务，添加后成为该上游服务的负责人。" {...bind("owners")} />
        <Check label="采用发现源声明的负责人" hint="发现源中声明了负责人时，以其为准。能够修改发现源数据的人可以借此指定负责人，请确认发现源可信。" {...bind("trustOwners")} />
        <Check label="自动添加上游服务" hint="发现服务后自动添加并生成工具。工具仍需审核，发布后才能调用。" {...bind("auto")} />
        {v.auto && (
          <Cols>
            <Search
              label="上游服务的默认凭证"
              none="不使用"
              options={options}
              hint={<>自动添加的上游服务将使用该凭证。供多个上游服务共用时，建议选择「网关签发的 JWT」，并将受众设置为 {"{host}"}。{me.can.admin && <Link to="/credentials/new">添加凭证</Link>}</>}
              {...bind("useCredential")}
            />
            <Check label="同时创建 MCP Server" hint="为每个上游服务创建同名的 MCP Server 并保持同步，由负责人审核后发布。" {...bind("grouped")} />
          </Cols>
        )}
      </Form>
    </Panel>
  )
}
