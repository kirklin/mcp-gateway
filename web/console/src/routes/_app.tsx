import { Link, Outlet, createFileRoute, useLocation, useMatchRoute } from "@tanstack/react-router"
import { LogOutIcon, SearchIcon } from "lucide-react"
import { useState } from "react"

import { Dialogs } from "@/components/dialogs"
import { Jump, openJump, shortcut, type Place } from "@/components/jump"
import { menuOf, placeOf } from "@/components/menu"
import { Corner } from "@/components/page"
import { Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarGroupContent, SidebarGroupLabel, SidebarHeader, SidebarInset, SidebarMenu, SidebarMenuBadge, SidebarMenuButton, SidebarMenuItem, SidebarProvider, SidebarTrigger, useSidebar } from "@/components/ui/sidebar"
import icon from "@/assets/icon.svg?no-inline"
import { loadMe } from "@/lib/api"
import { count } from "@/lib/format"
import { useOverview, useRefreshOverview } from "@/lib/overview"
import type { Me } from "@/lib/types"
import { roleNames } from "@/lib/words"

export const Route = createFileRoute("/_app")({
  beforeLoad: async () => ({ me: await loadMe() }),
  component: Shell,
})

function Shell() {
  const { me } = Route.useRouteContext()
  const [corner, setCorner] = useState<HTMLElement | null>(null)
  useRefreshOverview(me.can.view)
  const places: Place[] = [...menuOf(me).flatMap(([, items]) => items.map(({ to, name }) => ({ to, name }))), { to: "/mine", name: "个人中心" }]
  return (
    <SidebarProvider defaultOpen={!globalThis.document?.cookie.includes("sidebar_state=false")}>
      <Menu me={me} />
      <SidebarInset className="min-w-0">
        <div className="sticky top-0 z-20 flex h-11 shrink-0 items-center gap-1.5 border-section border-b bg-background px-2 md:px-3">
          <SidebarTrigger className="text-muted-foreground max-md:size-9" />
          <Crumbs />
          <div ref={setCorner} className="ml-auto flex items-center gap-2" />
        </div>
        <Corner value={corner}>
          <Outlet />
        </Corner>
      </SidebarInset>
      <Dialogs />
      {me.can.view && <Jump places={places} />}
    </SidebarProvider>
  )
}

// Crumbs 写出现在的位置。当前页的名称在下面一行，这里不重复。
function Crumbs() {
  const path = useLocation({ select: (l) => l.pathname.replace(/\/$/, "") })
  const place = placeOf(path)
  if (!place) return null
  return (
    <nav aria-label="当前位置" className="flex min-w-0 items-center gap-1.5 text-muted-foreground">
      <span className="truncate">{place.group}</span>
      {path !== place.item.to && (
        <>
          <span className="text-input" aria-hidden="true">
            /
          </span>
          <Link to={place.item.to} className="truncate rounded-xs outline-none hover:text-strong focus-visible:ring-3 focus-visible:ring-ring/35">
            {place.item.name}
          </Link>
        </>
      )}
    </nav>
  )
}

function Menu({ me }: { me: Me }) {
  const { data } = useOverview()
  const { setOpenMobile } = useSidebar()
  const match = useMatchRoute()
  const roles = [...new Set([...(me.user.roles ?? []), ...(me.user.claimRoles ?? [])])]
  const close = () => setOpenMobile(false)
  return (
    <Sidebar collapsible="icon">
      <SidebarHeader className="h-11 shrink-0 flex-row items-center gap-2 border-section border-b px-3 py-0 font-medium whitespace-nowrap text-strong">
        <img src={icon} alt="" className="size-6" />
        <span className="group-data-[collapsible=icon]:hidden">MCP 网关</span>
      </SidebarHeader>
      <SidebarContent role="navigation" aria-label="主菜单" className="gap-1 py-2">
        {me.can.view && (
          <SidebarGroup className="px-2 py-0">
            <SidebarMenu>
              <SidebarMenuItem>
                <SidebarMenuButton
                  tooltip="搜索"
                  onClick={() => {
                    close()
                    openJump()
                  }}
                >
                  <SearchIcon />
                  <span className="flex-1">搜索</span>
                  <kbd className="font-sans text-xs text-muted-foreground group-data-[collapsible=icon]:hidden max-md:hidden">{shortcut}</kbd>
                </SidebarMenuButton>
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarGroup>
        )}
        {menuOf(me).map(([title, items]) => (
          <SidebarGroup key={title} className="px-2 py-0">
            {title && <SidebarGroupLabel className="h-7 pt-1.5 group-data-[collapsible=icon]:-mt-6">{title}</SidebarGroupLabel>}
            <SidebarGroupContent>
              <SidebarMenu>
                {items.map((i) => {
                  const active = !!match({ to: i.to, fuzzy: i.to !== "/" })
                  const n = data && i.badge ? i.badge(data) : 0
                  return (
                    <SidebarMenuItem key={i.to}>
                      <SidebarMenuButton tooltip={i.name} className="h-7.5 max-md:h-9" isActive={active} render={<Link to={i.to} aria-current={active ? "page" : undefined} />} onClick={close}>
                        <i.icon />
                        <span>{i.name}</span>
                      </SidebarMenuButton>
                      {n > 0 && <SidebarMenuBadge className="top-1/2! -translate-y-1/2 font-normal text-muted-foreground">{count(n)}</SidebarMenuBadge>}
                    </SidebarMenuItem>
                  )
                })}
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        ))}
      </SidebarContent>
      <SidebarFooter className="border-section border-t p-2">
        <div className="flex items-center gap-1 group-data-[collapsible=icon]:flex-col">
          <Link to="/mine" onClick={close} title="个人中心" className="flex min-w-0 flex-1 items-center gap-2 rounded-sm p-1 outline-none hover:bg-sidebar-accent focus-visible:ring-3 focus-visible:ring-ring/35 [&.active]:bg-sidebar-accent">
            <span className="flex size-6 shrink-0 items-center justify-center rounded-sm bg-foreground/8 text-xs font-medium text-strong uppercase" aria-hidden="true">
              {[...me.user.name][0]}
            </span>
            <span className="flex min-w-0 flex-col leading-tight group-data-[collapsible=icon]:hidden">
              <span className="truncate text-strong">{me.user.name}</span>
              <span className="truncate text-xs text-muted-foreground">{roles.length ? roleNames(roles) : "个人中心"}</span>
            </span>
          </Link>
          <form method="post" action="/logout">
            <button type="submit" aria-label="退出登录" title="退出登录" className="flex size-8 items-center justify-center rounded-sm text-muted-foreground outline-none hover:bg-sidebar-accent hover:text-strong focus-visible:ring-3 focus-visible:ring-ring/35">
              <LogOutIcon className="size-4" />
            </button>
          </form>
        </div>
      </SidebarFooter>
    </Sidebar>
  )
}
