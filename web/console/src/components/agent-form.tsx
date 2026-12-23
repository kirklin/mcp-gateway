import { useState } from "react"

import { Small } from "@/components/bits"
import { Area, Cols, Form, Owners, Radios, Text, useFields } from "@/components/form"
import { Panel } from "@/components/page"
import { call } from "@/lib/api"
import { lines } from "@/lib/format"
import type { Agent } from "@/lib/types"

export const agentInput = (a: Agent) => ({ id: a.id, title: a.title, owners: a.owners, audiences: a.audiences, redirectUris: a.redirectUris, issuer: a.issuer, subject: a.subject, disabled: a.disabled })

// saved 收到的 secret 只有新生成时才有，仅此一次。
export function AgentForm({ old, saved }: { old?: Agent; saved: (id: string, secret: string) => unknown }) {
  const { v, bind } = useFields({
    id: old?.id ?? "",
    title: old?.title ?? "",
    owners: (old?.owners ?? []).join("\n"),
    audiences: (old?.audiences ?? []).join("\n"),
    redirectUris: (old?.redirectUris ?? []).join("\n"),
    issuer: old?.issuer ?? "",
    subject: old?.subject ?? "",
  })
  const [proof, setProof] = useState(old?.issuer ? "jwt" : "secret")
  const save = async () => {
    const id = v.id.trim().toLowerCase()
    const jwt = proof === "jwt"
    const { secret } = await call<{ secret: string }>(old ? "PUT" : "POST", "/agents" + (old ? "/" + old.id : ""), {
      id,
      title: v.title,
      owners: lines(v.owners),
      audiences: lines(v.audiences),
      redirectUris: lines(v.redirectUris),
      issuer: jwt ? v.issuer.trim() : "",
      subject: jwt ? v.subject.trim() : "",
      disabled: old?.disabled ?? false,
    })
    await saved(id, secret)
  }
  return (
    <Panel title={old && "设置"} pad>
      <Form submit={save} action={old ? "保存" : "注册"}>
        <Cols>
          {!old && <Text code required label="名称" placeholder="nightly-report" hint="注册后不可修改。仅支持小写字母、数字和 -。" {...bind("id")} />}
          <Text label="描述" placeholder="每日订单报表" hint="选填，显示在智能体列表中。" {...bind("title")} />
        </Cols>
        <Radios
          label="认证方式"
          value={proof}
          set={setProof}
          options={[
            ["secret", "客户端密钥", "由网关生成，智能体换取访问令牌时使用。"],
            ["jwt", "工作负载令牌（JWT）", "由 Kubernetes、SPIRE 等运行环境签发，无需管理密钥。"],
          ]}
        />
        {proof === "jwt" && (
          <>
            {old?.hasSecret && <Small>保存后，原密钥立即失效。</Small>}
            <Cols>
              <Text code required inputMode="url" label="签发方（Issuer）" placeholder="https://kubernetes.example.com" hint="对应令牌的 iss 声明，网关通过该地址获取公钥。" {...bind("issuer")} />
              <Text code required label="主体（Subject）" placeholder="system:serviceaccount:reports:nightly" hint="对应令牌的 sub 声明。" {...bind("subject")} />
            </Cols>
          </>
        )}
        <Cols>
          <Area code rows={2} label="回调地址" placeholder="https://assistant.example.com/callback" hint="选填，每行一个。智能体通过授权码流程代表用户调用时填写。" {...bind("redirectUris")} />
          <Area code rows={2} label="企业 IdP 中的客户端 ID" hint="选填，每行一个。填写后，智能体可以用企业 IdP 签发的用户令牌换取网关的访问令牌。" {...bind("audiences")} />
        </Cols>
        <Owners hint="负责人可以轮换该智能体的密钥。" {...bind("owners")} />
      </Form>
    </Panel>
  )
}
