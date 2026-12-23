// 添加和修改上游服务用的表单。
import { Link, useNavigate } from "@tanstack/react-router"
import { useEffect, useRef, useState, type ChangeEvent } from "react"

import { Act, Bullets, Cell, Grid, Notice, Row, Rw, Skipped, Small, Some } from "@/components/bits"
import { done, fail } from "@/components/dialogs"
import { Check, Choose, Cols, Form, Owners, Problem, Radios, Search, Text, Area, useFields } from "@/components/form"
import { Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldTitle } from "@/components/ui/field"
import { call, Failure } from "@/lib/api"
import { count, lines, suggest, toBase64 } from "@/lib/format"
import { useMe } from "@/lib/me"
import type { Credential, Found, Preview, Source } from "@/lib/types"
import { every, everyText, ownerNames } from "@/lib/words"

export function Notes({ skipped, auth }: { skipped: string[]; auth: string[] }) {
  return (
    <>
      {auth.length > 0 && (
        <Notice>
          <span>接口定义声明了以下认证方式：</span>
          <Bullets items={auth} />
        </Notice>
      )}
      {skipped.length > 0 && (
        <Notice>
          <Skipped items={skipped} />
        </Notice>
      )}
    </>
  )
}

export function SourceForm({ source, found, creds, saved }: { source?: Source; found?: Found; creds: Credential[]; saved?: () => unknown }) {
  const me = useMe()
  const navigate = useNavigate()
  const from = source ?? found
  const { v, setAll, bind } = useFields({
    protocol: from?.protocol || me.protocols[0].id,
    url: from?.url || "",
    name: from?.name || "",
    options: from?.options || ({} as Record<string, string>),
    credentialId: source?.credentialId ?? null,
    importUser: source?.importUser ?? null,
    owners: (from?.owners ?? []).join("\n"),
    everyMinutes: source?.everyMinutes ?? 60,
    give: false,
    document: null as string | null,
    fileName: "",
    text: "",
  })
  const [preview, setPreview] = useState<Preview | null>(null)
  const [problem, setProblem] = useState<Failure | null>(null)
  const picker = useRef<HTMLInputElement>(null)
  const proto = me.protocols.find((p) => p.id === v.protocol) ?? me.protocols[0]
  const missing = problem?.data.option
  useEffect(() => setPreview(null), [v.protocol, v.url, v.text, v.document, v.options, v.credentialId]) // 改了这些，之前的预览就不算数了

  const input = (options = v.options) => ({
    name: v.name || suggest(v.url),
    protocol: v.protocol,
    url: v.url,
    options,
    credentialId: v.credentialId,
    importUser: v.importUser,
    owners: lines(v.owners),
    everyMinutes: v.everyMinutes,
    document: v.document ?? (v.text.trim() ? toBase64(new TextEncoder().encode(v.text)) : undefined),
    foundId: found?.id,
  })
  const attempt = async (run: () => Promise<void>) => {
    setProblem(null)
    try {
      await run()
    } catch (err) {
      if (!(err instanceof Failure)) throw err
      setProblem(err)
    }
  }
  const look = (options = v.options) =>
    attempt(async () => {
      const out = await call<Preview>("POST", "/sources/preview", input(options))
      if (!v.name) bind("name").set(suggest(v.url))
      setPreview(out)
    })
  const save = () =>
    attempt(async () => {
      const { id } = await call<{ id: number }>(source ? "PUT" : "POST", source ? "/sources/" + source.id : "/sources", input())
      done(source ? "已保存" : "已添加，请审核工具")
      if (source) await saved?.()
      else await navigate({ to: "/review", search: { source: String(id) } })
    })
  const pickFile = async (e: ChangeEvent<HTMLInputElement>) => {
    let file = e.target.files?.[0]
    if (file && file.size > 10 * 2 ** 20) {
      fail(new Error("文件不能超过10MB。"))
      e.target.value = ""
      file = undefined
    }
    const document = file ? toBase64(new Uint8Array(await file.arrayBuffer())) : null
    setAll((old) => ({ ...old, document, fileName: file?.name ?? "" }))
  }
  const option = (name: string) => (x: string) => setAll((old) => ({ ...old, options: { ...old.options, [name]: x } }))
  const minutes = every.some(([m]) => m === v.everyMinutes) ? every : [...every, [v.everyMinutes, everyText(v.everyMinutes)] as [number, string]]

  return (
    <>
      <Panel title={source && "设置"} pad>
        <Form
          submit={source || preview ? save : () => look()}
          action={source ? "保存" : preview ? "添加" : "预览"}
          extra={
            source && (
              <>
                <Act variant="outline" run={() => look()}>
                  预览
                </Act>
                <Small>修改地址、选项或凭证后，保存时会重新同步接口定义。</Small>
              </>
            )
          }
        >
          {!source && !found && <Radios label="协议类型" value={v.protocol} set={(protocol) => setAll((old) => ({ ...old, protocol, options: {} }))} options={me.protocols.map((p) => [p.id, p.title])} />}
          <Text code inputMode="url" label="地址" placeholder={proto.urlHint} {...bind("url")} />
          {proto.document &&
            (v.give || (source?.hasDocument && !v.url) ? (
              <Cols>
                <Field>
                  <FieldTitle>上传接口定义</FieldTitle>
                  <input ref={picker} type="file" className="hidden" onChange={pickFile} />
                  <div className="flex min-w-0 items-center gap-2">
                    <Button type="button" variant="outline" onClick={() => picker.current?.click()}>
                      选择文件
                    </Button>
                    <span className="min-w-0 break-all text-muted-foreground">{v.fileName || "未选择文件"}</span>
                  </div>
                  <FieldDescription className="text-xs">
                    {proto.document}。{source?.hasDocument && "未选择时，沿用已上传的文件。"}
                  </FieldDescription>
                </Field>
                {!v.document && !proto.binary && <Area code label="或粘贴接口定义" rows={4} {...bind("text")} />}
              </Cols>
            ) : (
              <button type="button" className="-mt-2 w-fit text-xs link" onClick={() => bind("give").set(true)}>
                无法访问该地址？上传接口定义
              </button>
            ))}
          {proto.options.map((o) =>
            o.bool ? (
              <Check key={o.name} label={o.title} hint={o.hint} value={v.options[o.name] === "true"} set={(x) => option(o.name)(x ? "true" : "")} />
            ) : (
              <div key={o.name} className="flex flex-col gap-2">
                <Text code label={o.title} hint={o.hint} value={v.options[o.name] || ""} set={option(o.name)} invalid={missing === o.name} />
                {missing === o.name && (
                  <Notice kind="warn">
                    {problem?.data.suggest?.length ? (
                      <>
                        <span>接口定义中声明的地址，确认后点击填入：</span>
                        {problem.data.suggest.map((x) => (
                          <button
                            key={x}
                            type="button"
                            className="w-fit text-left break-all link"
                            onClick={() => {
                              option(o.name)(x)
                              look({ ...v.options, [o.name]: x }).catch(fail)
                            }}
                          >
                            {x}
                          </button>
                        ))}
                      </>
                    ) : (
                      `请填写${o.title}。`
                    )}
                  </Notice>
                )}
              </div>
            ),
          )}
          <Search
            label="凭证"
            none="不使用"
            value={v.credentialId}
            set={(id) => setAll((old) => ({ ...old, credentialId: id, importUser: creds.find((c) => c.id === id)?.kind === "user" ? me.user.id : null }))}
            options={creds.map((c) => [c.id, `${c.name}（仅限 ${c.hosts.join("、")}）`])}
            hint={
              <>
                用于获取接口定义和调用上游接口。
                {v.importUser && (v.importUser === me.user.id ? "获取接口定义时使用你的授权，调用工具时使用各用户自己的授权。" : "获取接口定义时使用其他用户的授权。")}
                {me.can.admin && <Link to="/credentials/new">添加凭证</Link>}
              </>
            }
          />
          <Cols>
            <Text label="名称" placeholder={suggest(v.url) || "orders"} hint="显示在上游服务列表中。" {...bind("name")} />
            <Choose label="自动同步" options={minutes} {...bind("everyMinutes")} />
          </Cols>
          {me.can.admin ? (
            <Owners hint="负责人可以修改和审核该上游服务的工具，留空则仅管理员可以审核。" {...bind("owners")} />
          ) : (
            !!from?.owners.length && <Small>负责人：{ownerNames(from.owners)}</Small>
          )}
          {!missing && <Problem error={problem} />}
        </Form>
      </Panel>
      {preview && (
        <>
          <Notes skipped={preview.skipped} auth={preview.auth} />
          <Panel title={`可生成${count(preview.tools.length)}个工具`}>
            <Some rows={preview.tools}>
              {(rows) => (
                <Grid head={["工具", "类型", "描述@sm", "接口@lg"]}>
                  {rows.map((t) => (
                    <Row key={t.key}>
                      <Cell title={t.name}>
                        <code className="font-medium">{t.name}</code>
                      </Cell>
                      <Cell>
                        <Rw write={t.write} />
                      </Cell>
                      <Cell fill from="sm" title={t.description}>{t.description || <span className="text-yellow-700 dark:text-yellow-400">缺少描述</span>}</Cell>
                      <Cell from="lg" className="text-muted-foreground" title={t.key}>{t.key}</Cell>
                    </Row>
                  ))}
                </Grid>
              )}
            </Some>
          </Panel>
        </>
      )}
    </>
  )
}
