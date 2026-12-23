// 当前登录的人，以及每个页面要有的权限。
import { getRouteApi } from "@tanstack/react-router"

import type { Me } from "./types.ts"

export class Denial extends Error {}

const app = getRouteApi("/_app")
export const useMe = (): Me => app.useRouteContext({ select: (c) => c.me })

// need 放在页面的 beforeLoad 里，没有权限就不打开。
export const need =
  (right: keyof Me["can"]) =>
  ({ context }: { context: { me: Me } }) => {
    if (!context.me.can[right]) throw new Denial()
  }

// words 取出网址里的参数。
export const words =
  <K extends string>(...names: K[]) =>
  (search: Record<string, unknown>) =>
    Object.fromEntries(names.filter((n) => search[n]).map((n) => [n, String(search[n])])) as Partial<Record<K, string>>
