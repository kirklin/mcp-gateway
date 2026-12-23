// 左边的菜单。顶栏上的位置也从这里来。
import { BotIcon, BoxesIcon, ChartColumnIcon, ClipboardCheckIcon, FileClockIcon, KeyRoundIcon, RadarIcon, RocketIcon, ScrollTextIcon, ServerIcon, ShieldCheckIcon, UserRoundIcon, UsersRoundIcon, WrenchIcon } from "lucide-react"

import type { Me, Overview } from "@/lib/types"

export type Item = { to: string; name: string; icon: typeof BotIcon; need?: keyof Me["can"]; badge?: (o: Overview) => number }

const menu: [title: string, items: Item[]][] = [
  ["", [{ to: "/", name: "概览", icon: ChartColumnIcon, need: "view" }]],
  [
    "接入",
    [
      { to: "/sources", name: "上游服务", icon: ServerIcon, need: "view" },
      { to: "/discoveries", name: "服务发现", icon: RadarIcon, need: "view", badge: (o) => o.counts.found },
      { to: "/review", name: "工具审核", icon: ClipboardCheckIcon, need: "view", badge: (o) => o.counts.pending },
      { to: "/tools", name: "工具", icon: WrenchIcon, need: "view" },
    ],
  ],
  [
    "发布",
    [
      { to: "/servers", name: "MCP Server", icon: BoxesIcon, need: "view" },
      { to: "/releases", name: "发布管理", icon: RocketIcon, need: "view", badge: (o) => o.changed.length },
    ],
  ],
  [
    "访问控制",
    [
      { to: "/policies", name: "访问策略", icon: ShieldCheckIcon, need: "view" },
      { to: "/credentials", name: "凭证", icon: KeyRoundIcon, need: "view" },
      { to: "/agents", name: "智能体", icon: BotIcon, need: "view" },
      { to: "/users", name: "用户", icon: UsersRoundIcon, need: "admin", badge: (o) => o.counts.signUps },
    ],
  ],
  [
    "日志",
    [
      { to: "/calls", name: "调用日志", icon: ScrollTextIcon },
      { to: "/changes", name: "审计日志", icon: FileClockIcon, need: "view" },
    ],
  ],
]

// 普通用户只有这两页，不分组，也不用搜索。
const plain: typeof menu = [
  [
    "",
    [
      { to: "/mine", name: "个人中心", icon: UserRoundIcon },
      { to: "/calls", name: "调用日志", icon: ScrollTextIcon },
    ],
  ],
]

export const menuOf = (me: Me) => (me.can.view ? menu.map(([title, items]) => [title, items.filter((i) => !i.need || me.can[i.need])] as const) : plain)

// placeOf 是一个地址在菜单里的位置：哪一组的哪一项。
export function placeOf(path: string) {
  for (const [group, items] of menu) {
    const item = items.find((i) => i.to !== "/" && (path === i.to || path.startsWith(i.to + "/")))
    if (item) return { group, item }
  }
}
