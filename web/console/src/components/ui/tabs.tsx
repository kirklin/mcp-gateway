"use client"

import * as React from "react"
import * as TabsPrimitive from "@ui-sdk/react/tabs"
import { cn } from "cn"

function Tabs({
  className,
  orientation = "horizontal",
  ...props
}: React.ComponentProps<typeof TabsPrimitive.Tabs>) {
  return (
    <TabsPrimitive.Tabs
      orientation={orientation}
      className={cn(
        "group/tabs flex gap-2 data-horizontal:flex-col",
        className
      )}
      {...props}
    />
  )
}

// 一条底线，选中的那个下面是一条墨色的线。
function TabsList({ className, ...props }: React.ComponentProps<typeof TabsPrimitive.TabsList>) {
  return (
    <TabsPrimitive.TabsList
      className={cn("flex w-full gap-1 overflow-x-auto border-b text-muted-foreground no-scrollbar", className)}
      {...props}
    />
  )
}

function TabsTrigger({
  className,
  ...props
}: React.ComponentProps<typeof TabsPrimitive.TabsTab>) {
  return (
    <TabsPrimitive.TabsTab
      className={cn(
        "relative inline-flex h-9 items-center gap-1.5 border-b-2 border-transparent px-2.5 text-sm whitespace-nowrap transition-colors outline-none hover:text-strong focus-visible:bg-accent disabled:pointer-events-none disabled:opacity-50 aria-disabled:pointer-events-none aria-disabled:opacity-50 data-[selected]:border-strong data-[selected]:font-medium data-[selected]:text-strong data-active:border-strong data-active:font-medium data-active:text-strong",
        className
      )}
      {...props}
    />
  )
}

function TabsContent({
  className,
  ...props
}: React.ComponentProps<typeof TabsPrimitive.TabsPanel>) {
  return (
    <TabsPrimitive.TabsPanel
      className={cn("flex-1 text-sm outline-none", className)}
      {...props}
    />
  )
}

export { Tabs, TabsList, TabsTrigger, TabsContent }
