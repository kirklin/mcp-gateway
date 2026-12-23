import { useNavigate } from "@tanstack/react-router"

import { Copy } from "@/components/bits"
import { done } from "@/components/dialogs"
import { Area, Check, Choose, Cols, Form, Radios, Text, useFields } from "@/components/form"
import { Panel } from "@/components/page"
import { call } from "@/lib/api"
import { hostOf, lines } from "@/lib/format"
import { useMe } from "@/lib/me"
import type { Credential } from "@/lib/types"
import { credentialKinds } from "@/lib/words"

const spaced = (s: string) => s.split(/\s+/).filter(Boolean)

export function CredentialForm({ old }: { old?: Credential }) {
  const me = useMe()
  const navigate = useNavigate()
  const was = (old?.settings ?? {}) as Record<string, any>
  const { v, bind } = useFields({
    kind: old?.kind ?? "header",
    name: old?.name ?? "",
    hosts: (old?.hosts ?? []).join("\n"),
    secret: "",
    header: (was.name ?? "") as string,
    prefix: (was.prefix ?? "Bearer ") as string,
    audience: (was.audience ?? "") as string,
    resource: (was.resource ?? "") as string,
    authorizeUrl: (was.authorizeUrl ?? "") as string,
    tokenUrl: (was.tokenUrl ?? "") as string,
    revokeUrl: (was.revokeUrl ?? "") as string,
    clientId: (was.clientId ?? "") as string,
    authStyle: (was.authStyle ?? "") as string,
    scopes: ((was.scopes ?? []) as string[]).join(" "),
    internal: !!was.internal,
    auto: !old,
  })
  const { kind } = v
  const oauth = kind === "client" || kind === "user"
  const auto = kind === "user" && v.auto
  const needSecret = kind === "header" || kind === "query" || kind === "client"
  const save = async () => {
    const t = (k: "header" | "audience" | "resource" | "authorizeUrl" | "tokenUrl" | "revokeUrl" | "clientId") => v[k].trim()
    const common = { scopes: spaced(v.scopes), resource: t("resource"), internal: v.internal }
    const settings = {
      header: { name: t("header") || "Authorization", prefix: v.prefix },
      query: { name: t("header") },
      jwt: { audience: t("audience"), ...(t("header") && { name: t("header") }) },
      client: { ...common, tokenUrl: t("tokenUrl"), clientId: t("clientId"), authStyle: v.authStyle },
      user: auto ? common : { ...common, authorizeUrl: t("authorizeUrl"), tokenUrl: t("tokenUrl"), revokeUrl: t("revokeUrl"), clientId: t("clientId"), authStyle: v.authStyle, issuer: was.issuer ?? "", checkIssuer: !!was.checkIssuer },
    }[kind]
    const hosts = lines(v.hosts)
    await call(old ? "PUT" : "POST", "/credentials" + (old ? "/" + old.id : ""), { name: v.name, kind, hosts: hosts.length ? hosts : auto ? [hostOf(v.resource)] : [], settings, secret: v.secret })
    done("已保存，立即生效")
    await navigate({ to: "/credentials" })
  }
  return (
    <Panel pad>
      <Form submit={save}>
        {!old && <Radios label="类型" options={Object.entries(credentialKinds).map(([k, [name, hint]]) => [k, name, hint])} {...bind("kind")} />}
        <Cols>
          <Text required label="名称" placeholder="github" {...bind("name")} />
          {kind === "header" && (
            <>
              <Text code label="请求头" placeholder="Authorization" {...bind("header")} />
              <Text code label="密钥前缀" hint={'例如"Bearer "，末尾包含一个空格。'} {...bind("prefix")} />
            </>
          )}
          {kind === "query" && <Text code required label="参数名" placeholder="api_key" {...bind("header")} />}
          {kind === "jwt" && (
            <>
              <Text code required label="受众（Audience）" placeholder="orders" hint="上游服务应校验 aud 声明。供多个上游服务共用时填写 {host}，签发时替换为各服务的主机名。" {...bind("audience")} />
              <Text code label="请求头" placeholder="Authorization" {...bind("header")} />
            </>
          )}
        </Cols>
        {kind === "user" && !old && <Check label="自动发现授权服务器元数据" hint="发现失败时，可取消勾选并手动填写。" {...bind("auto")} />}
        {auto && <Text code required inputMode="url" label="MCP Server 地址" placeholder="https://mcp.notion.com/mcp" {...bind("resource")} />}
        {oauth && !auto && (
          <Cols>
            {kind === "user" && <Text code required inputMode="url" label="授权端点" placeholder="https://github.com/login/oauth/authorize" {...bind("authorizeUrl")} />}
            <Text code required inputMode="url" label="令牌端点" placeholder="https://github.com/login/oauth/access_token" {...bind("tokenUrl")} />
            <Text code required label="客户端 ID" {...bind("clientId")} />
            <Choose label="客户端认证方式" options={[["", "自动"], ["basic", "client_secret_basic"], ["post", "client_secret_post"], ["none", "none（无密钥）"]]} {...bind("authStyle")} />
            {kind === "user" && <Text code inputMode="url" label="吊销端点" hint="选填，用户撤销授权时，通知第三方吊销令牌。" {...bind("revokeUrl")} />}
            <Text code label="资源标识（Resource）" hint={kind === "user" ? "选填，上游为 MCP Server 时填写其地址。" : "选填，授权服务器要求时填写。"} {...bind("resource")} />
          </Cols>
        )}
        {kind === "user" && !auto && (
          <div className="flex flex-col gap-2">
            <p className="text-xs text-muted-foreground">在第三方平台注册 OAuth 应用时，回调地址填写：</p>
            <Copy label="回调地址" text={me.callback} />
          </div>
        )}
        {oauth && (
          <>
            <Text code label="权限范围（Scope）" placeholder="repo read:user" hint="选填，多个 scope 用空格分隔。" {...bind("scopes")} />
            <Check label="授权服务器部署在内网" {...bind("internal")} />
          </>
        )}
        {(needSecret || (kind === "user" && !auto)) && (
          <Text type="password" autoComplete="off" label={oauth ? "客户端密钥" : "密钥"} required={needSecret && !old?.hasSecret && v.authStyle !== "none"} placeholder={old?.hasSecret ? "已保存，留空则不修改" : ""} hint="加密存储，保存后不可查看。" {...bind("secret")} />
        )}
        <Area
          code
          rows={2}
          label="允许的目标主机"
          name="允许的目标主机"
          required={!auto}
          placeholder={auto ? hostOf(v.resource) || "默认仅限以上地址" : "api.example.com"}
          hint="每行一个，非默认端口需写明，例如 orders.internal:8080。支持通配符 *.example.com，端口可填写 *。凭证不会发送至列表以外的主机。"
          {...bind("hosts")}
        />
      </Form>
    </Panel>
  )
}
