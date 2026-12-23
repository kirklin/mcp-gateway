import type { Schema } from "./types.ts"

type Node = Exclude<Schema, boolean>

// typeOf 把参数的类型写成一小段，例如 string、"a" | "b"、integer[]。
export function typeOf(s: Schema | undefined, root?: Schema | null, depth = 0): string {
  if (!s || typeof s !== "object") return "任意"
  if (s.$ref) {
    const target = follow(s, root)
    return target && depth < 4 ? typeOf(target, root, depth + 1) : "object"
  }
  if (s.const !== undefined) return JSON.stringify(s.const)
  if (s.enum) return s.enum.slice(0, 6).map((x) => JSON.stringify(x)).join(" | ") + (s.enum.length > 6 ? " | ..." : "")
  const any = s.anyOf || s.oneOf
  if (any && !s.type) return [...new Set(any.map((x) => typeOf(x, root, depth + 1)))].join(" | ")
  if (s.type === "array") return `${typeOf(s.items, root, depth + 1)}[]`
  return Array.isArray(s.type) ? s.type.join(" | ") : s.type || (s.properties ? "object" : "任意")
}

const follow = (s: Node, root?: Schema | null): Schema | undefined => (s.$ref ? (root && typeof root === "object" ? root.$defs?.[s.$ref.split("/").pop()!] : undefined) : s)

export type Param = { name: string; type: string; required: boolean; text: string }

export function paramsOf(schema: Schema | null | undefined): Param[] {
  const s: Node = schema && typeof schema === "object" ? schema : {}
  return Object.entries(s.properties ?? {}).map(([name, p]) => ({ name, type: typeOf(p, s), required: !!s.required?.includes(name), text: (typeof p === "object" && p.description) || "" }))
}

// fieldsOf 把里面几层的参数也列出来，写成 body.name、items[].id。
export function fieldsOf(schema: Schema | null | undefined, root = schema, prefix = "", depth = 0): Param[] {
  const s = schema && typeof schema === "object" ? follow(schema, root) : null
  if (!s || typeof s !== "object" || !s.properties || depth > 3) return []
  return Object.entries(s.properties).flatMap(([key, p]) => {
    const name = prefix + key
    const node = typeof p === "object" ? follow(p, root) : null
    const inner = typeof node === "object" && node?.type === "array" ? node.items : node
    return [{ name, type: typeOf(p, root), required: !!s.required?.includes(key), text: (typeof p === "object" && p.description) || "" }, ...fieldsOf(inner, root, name + (inner === node ? "." : "[]."), depth + 1)]
  })
}

// blank 是固定一个参数时先填上的值。
export const blank = (type: string) => (type === "string" ? "" : type === "boolean" ? false : type === "integer" || type === "number" ? 0 : null)
