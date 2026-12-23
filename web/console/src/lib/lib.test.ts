import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { test } from "node:test"

import { Failure } from "./api.ts"
import { change, metrics, ms, rateScale, scale, slotMark, slotName } from "./chart.ts"
import { explain } from "./explain.ts"
import { ago, lines, matches, suggest, toBase64 } from "./format.ts"
import { fieldsOf, paramsOf, typeOf } from "./schema.ts"
import type { Log, Me } from "./types.ts"
import { phase, turn, wave } from "./wave.ts"
import { everyText, groupState, isOwner, ownerNames, ruleText } from "./words.ts"

test("相对时间的写法", () => {
  const now = new Date(2026, 11, 23, 15, 0, 0)
  const at = (...a: [number, number, number, number?, number?, number?]) => ago(new Date(...a), now)
  assert.equal(at(2026, 11, 23, 14, 59, 30), "刚刚")
  assert.equal(at(2026, 11, 23, 14, 55), "5分钟前")
  assert.equal(at(2026, 11, 23, 3, 0), "12小时前")
  assert.equal(at(2026, 11, 22, 23, 0), "昨天")
  assert.equal(at(2026, 11, 20), "12月20日")
  assert.equal(at(2025, 11, 20), "2025年12月20日")
  assert.equal(at(2026, 11, 23, 15, 10), "10分钟后")
  assert.equal(at(2026, 11, 24, 15), "明天")
  assert.equal(at(2026, 11, 23, 15, 0, 20), "即将")
})

test("一条策略写成一句话", () => {
  const rule = { subject: "*", agent: "*", server: "*", tool: "*", access: "all", effect: "allow" } as const
  assert.equal(ruleText(rule), "允许所有用户调用全部 MCP Server 中的全部工具")
  assert.equal(ruleText({ ...rule, subject: "role:admin", server: "orders", access: "read" }), '允许角色"管理员"调用 orders 中的只读工具')
  assert.equal(ruleText({ ...rule, subject: "user:zhang", agent: "@helper", tool: "get_*", access: "write", effect: "deny" }), '拒绝"zhang"通过 @helper 调用全部 MCP Server 中的 get_*（仅限写操作工具）')
  assert.equal(ruleText({ ...rule, subject: "agent", agent: "@nightly", server: "orders" }), "允许 @nightly 以机器身份调用 orders 中的全部工具")
  assert.equal(ruleText({ ...rule, subject: "agent", agent: "@*" }), "允许所有已注册的智能体以机器身份调用全部 MCP Server 中的全部工具")
})

test("参数的类型", () => {
  const root = { $defs: { Money: { type: "integer" } }, required: ["id"], properties: { id: { type: "string", description: "编号" }, tags: { type: "array", items: { enum: ["a", "b"] } }, sum: { $ref: "#/$defs/Money" }, any: true } }
  assert.deepEqual(paramsOf(root), [
    { name: "id", type: "string", required: true, text: "编号" },
    { name: "tags", type: '"a" | "b"[]', required: false, text: "" },
    { name: "sum", type: "integer", required: false, text: "" },
    { name: "any", type: "任意", required: false, text: "" },
  ])
  assert.equal(typeOf({ anyOf: [{ type: "string" }, { type: "null" }] }), "string | null")
  assert.deepEqual(paramsOf(null), [])

  const deep = { $defs: { Item: { type: "object", required: ["id"], properties: { id: { type: "string" }, next: { $ref: "#/$defs/Item" } } } }, required: ["body"], properties: { body: { type: "object", properties: { items: { type: "array", items: { $ref: "#/$defs/Item" } } } } } }
  const names = fieldsOf(deep).map((p) => (p.required ? "*" : "") + p.name)
  assert.deepEqual(names.slice(0, 4), ["*body", "body.items", "*body.items[].id", "body.items[].next"])
  assert.ok(names.length < 10, "自己套自己的结构不能一直展开")
})

test("审计日志换成界面上的叫法", () => {
  const me = { protocols: [{ id: "http", title: "HTTP 接口", options: [{ name: "baseURL", title: "请求地址", bool: false }] }], finders: [{ id: "catalog", title: "服务目录" }] } as unknown as Me
  const log = (detail: Log["detail"]) => explain({ detail } as Log, me)
  assert.deepEqual(log({ protocol: "http", options: { baseURL: "http://a" }, owners: ["role:x", "li"], everyMinutes: 60 }), [["协议类型", "HTTP 接口"], ["自动同步", "每小时"], ["负责人", '角色"x"、li'], ["请求地址", "http://a"]])
  assert.deepEqual(log({ kind: "catalog", auto: true, namespaces: [] }), [["自动添加", "是"], ["类型", "服务目录"]])
  assert.deepEqual(log({ subject: "*", agent: "*", server: "*", tool: "*", access: "all", effect: "deny", note: "" }), [["策略", "拒绝所有用户调用全部 MCP Server 中的全部工具"]])
  assert.deepEqual(log({ subject: "system:x", issuer: "https://a" }), [["签发方（Issuer）", "https://a"], ["主体（Subject）", "system:x"]])
  assert.deepEqual(log({ changes: ["新增 a"], left: [], unknown: 1 }), [["变更", ["新增 a"]], ["unknown", "1"]])
  assert.deepEqual(log(null), [])
})

test("刻度最多四格", () => {
  for (const n of [0, 1, 3, 4, 5, 9, 37, 99, 101, 4321, 9e6]) {
    const { ceil, ticks } = scale(n)
    assert.ok(ceil >= n && ticks.length <= 5 && ticks.at(-1) === ceil, `${n}：${ticks}`)
  }
})

test("其他", () => {
  assert.equal(new Failure(400, "请填写名称").message, "请填写名称。")
  assert.equal(new Failure(400, "已存在。").message, "已存在。")
  assert.deepEqual(lines("a, b\n\nc，d"), ["a", "b", "c", "d"])
  assert.ok(matches("Order 查", "getOrder", "查询订单") && !matches("refund 查", "getOrder", "查询订单") && matches("", "x"))
  assert.equal(suggest("https://api.orders.internal:8080/openapi.json"), "orders")
  assert.equal(suggest("http://10.0.0.1/x"), "")
  assert.equal(toBase64(new TextEncoder().encode("中")), "5Lit")
  assert.deepEqual([15, 60, 120, 2880, 7].map(everyText), ["每15分钟", "每小时", "每2小时", "每2天", "每7分钟"])
  assert.equal(ownerNames(["role:a", "b"]), '角色"a"、b')
  assert.ok(isOwner({ user: { name: "li", roles: ["a"], claimRoles: null } } as Me, ["role:a"]))
  assert.deepEqual(groupState({ live: 3, versions: 3, changed: true }).map((x) => x[0]), ["线上版本3", "有变更待发布"])
  assert.deepEqual([groupState({ live: 0, versions: 2, changed: false })[0][0], groupState({ live: 0, versions: 0, changed: true })[0][0]], ["已下线", "未发布"])
})

test("成功率和耗时的写法", () => {
  const t = (ok: number, other: number, failed: number, p95 = 0) => ({ ok, other, failed, p95 })
  assert.equal(metrics.rate.of(t(0, 0, 0)), null)
  assert.equal(metrics.p95.of(t(0, 0, 0)), null)
  assert.equal(metrics.rate.text(metrics.rate.of(t(19, 1, 0))!), "95%")
  assert.equal(metrics.rate.text(9999 / 10000), "99.9%")
  assert.equal(metrics.rate.text(1), "100%")
  assert.deepEqual([0, 12.2, 999, 1090, 12345].map(ms), ["<1 ms", "13 ms", "999 ms", "1.09 s", "12.3 s"])
  assert.deepEqual([0.97, 0.85, 0.6, 0.1].map((v) => rateScale(v).floor), [0.9, 0.8, 0.5, 0])
})

test("和上个周期相比", () => {
  const t = (ok: number, failed: number, p95 = 0) => ({ ok, other: 0, failed, p95 })
  assert.deepEqual(change("calls", t(120, 0), t(100, 0)), { text: "20%", way: "up", good: undefined })
  assert.deepEqual(change("rate", t(90, 10), t(95, 5)), { text: "5个百分点", way: "down", good: false })
  assert.deepEqual(change("failed", t(10, 0), t(10, 4)), { text: "100%", way: "down", good: true })
  assert.deepEqual(change("p95", t(1, 0, 50), t(1, 0, 50)), { text: "持平", way: "same" })
  assert.equal(change("failed", t(10, 3), t(10, 0)), null) // 从零开始涨，算不出百分比
  assert.equal(change("calls", t(10, 0)), null)
  assert.equal(change("rate", t(0, 0), t(10, 0)), null)
})

test("一格时间怎么写", () => {
  const slots = (n: number, start: Date, hours: number) => Array.from({ length: n }, (_, i) => ({ at: new Date(start.getTime() + i * hours * 3600e3).toISOString(), ok: 0, other: 0, failed: 0, p95: 0 }))
  const day = slots(24, new Date(2026, 11, 22, 17), 1)
  assert.equal(slotName(day, 0, "day"), "17:00至18:00")
  assert.equal(slotName(day, 6, "day"), "23:00至24:00")
  assert.equal(slotName(day, 23, "day"), "16:00至现在")
  assert.equal(slotMark(day, 23, "day"), "16:00")
  assert.equal(slotMark(day, 22, "day"), "")
  const week = slots(28, new Date(2026, 11, 17), 6)
  assert.equal(slotName(week, 1, "week"), "12月17日 06:00至12:00")
  assert.equal(slotMark(week, 4, "week"), "12/18")
  assert.equal(slotMark(week, 5, "week"), "")
  const month = slots(30, new Date(2026, 10, 24), 24)
  assert.equal(slotName(month, 29, "month"), "12月23日")
  assert.equal(slotMark(month, 29, "month"), "12/23")
})

test("标志和加载动画是同一个公式", () => {
  const icon = readFileSync(new URL("../assets/icon.svg", import.meta.url), "utf8")
  assert.ok(icon.includes(wave(0)), "公式改了，标志没有重新生成，请运行 pnpm icon")
  assert.equal(wave(turn), wave(0)) // 走完一轮正好接上，不会跳
  assert.equal(phase(0), 0)
  assert.equal(phase(1600), 0)
  for (let t = 0; t < 1590; t += 10) assert.ok(phase(t + 10) > phase(t)) // 一直往前走，不回头
})
