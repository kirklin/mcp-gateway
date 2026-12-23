import type { Me } from "./types.ts"

// Failure 是接口返回的报错，message 可以直接给人看。
export class Failure extends Error {
  readonly status: number
  readonly data: { connect?: number; skipped?: string[]; option?: string; suggest?: string[] }

  constructor(status: number, text: string, data?: Failure["data"] | null) {
    super(/[。？！：]$/.test(text) ? text : text + "。") // 后端给的报错末尾不带句号
    this.status = status
    this.data = data ?? {}
  }
}

export async function call<T = unknown>(method: "GET" | "POST" | "PUT" | "DELETE", path: string, body?: unknown): Promise<T> {
  const send = method === "POST" || method === "PUT"
  let res: Response
  try {
    res = await fetch("/api" + path, { method, headers: send ? { "Content-Type": "application/json" } : {}, body: send ? JSON.stringify(body ?? {}) : undefined })
  } catch {
    throw new Failure(0, "无法连接网关，请检查网络后重试")
  }
  const out = await res.json().catch(() => ({}))
  if (res.status === 401) {
    location.href = "/login?next=" + encodeURIComponent(location.pathname + location.search)
    throw new Failure(401, "登录已过期，请重新登录")
  }
  if (!res.ok) throw new Failure(res.status, out.error || `网关内部错误（HTTP ${res.status}），请稍后重试`, out.data)
  if (method !== "GET") dispatchEvent(new Event("changed")) // 菜单上的数字要跟着变
  return out
}

export const get = <T>(path: string) => call<T>("GET", path)

// 登录的人和权限，打开网页时取一次。
let me: Promise<Me> | undefined
export function loadMe() {
  me ??= get<Me>("/me").catch((err) => {
    me = undefined
    throw err
  })
  return me
}
