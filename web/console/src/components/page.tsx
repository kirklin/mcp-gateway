// 页面的骨架，以及加载中、出错和找不到时的样子。
import { Link, useRouter, type ErrorComponentProps } from "@tanstack/react-router"
import { InfoIcon } from "lucide-react"
import { createContext, use, useEffect, useState, type ReactNode } from "react"
import { createPortal } from "react-dom"
import { cn } from "cn"

import { Button } from "@/components/ui/button"
import { Card } from "@/components/ui/card"
import { Empty as EmptyBox, EmptyContent, EmptyDescription } from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { Notice } from "@/components/bits"
import { Failure } from "@/lib/api"
import { Denial } from "@/lib/me"

// Corner 是顶栏的右上角，由外框提供，页面把时间范围放进去。
export const Corner = createContext<HTMLElement | null>(null)

// Page 上面是标题行：名称、说明和状态在左边，操作在右边。tabs 接在标题行下面。narrow 用在只有表单的页面。
export function Page({ title, text, range, tags, actions, tabs, narrow, children }: { title: string; text?: ReactNode; range?: ReactNode; tags?: ReactNode; actions?: ReactNode; tabs?: ReactNode; narrow?: boolean; children?: ReactNode }) {
  const corner = use(Corner)
  useEffect(() => {
    document.title = `${title} - MCP 网关`
  }, [title])
  return (
    <>
      {range && corner && createPortal(range, corner)}
      <header className="z-10 border-section border-b bg-background md:sticky md:top-11">
        <div className="flex min-h-11 flex-wrap items-center justify-between gap-x-6 gap-y-2 px-3 py-2 md:px-4">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
            <h1 className="text-lg leading-6 font-medium break-all">{title}</h1>
            {text && <Help>{text}</Help>}
            {tags}
          </div>
          {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
        </div>
        {tabs && <div className="px-1.5 *:border-b-0 md:px-2.5">{tabs}</div>}
      </header>
      <div className={cn("flex w-full flex-col gap-3 p-3 pb-16 md:px-4", narrow && "max-w-3xl")}>{children}</div>
    </>
  )
}

// Help 是标题旁边的说明，指上去或按一下就显示。
function Help({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <span className="sr-only">{children}</span>
      <Tooltip open={open} onOpenChange={setOpen}>
        <TooltipTrigger
          render={
            <button type="button" aria-label="说明" onClick={() => setOpen(true)} className="relative rounded-full text-muted-foreground outline-none after:absolute after:-inset-2 hover:text-strong focus-visible:ring-3 focus-visible:ring-ring/35">
              <InfoIcon className="size-3.5" />
            </button>
          }
        />
        <TooltipContent side="bottom" align="start" className="max-w-80">
          {children}
        </TooltipContent>
      </Tooltip>
    </>
  )
}

// Panel 是一块内容。表格直接放进去，其他内容用 pad 留出边距。note 是标题下面的一句说明。
export function Panel({ title, note, side, pad, children, className }: { title?: ReactNode; note?: ReactNode; side?: ReactNode; pad?: boolean; children: ReactNode; className?: string }) {
  return (
    <Card className={cn("gap-0 py-0", className)}>
      {title && (
        <div className={cn("flex min-h-10 flex-wrap items-center justify-between gap-2 px-3 py-2", pad ? "pb-0" : "border-b")}>
          <div className="min-w-0">
            <h2 className="font-medium">{title}</h2>
            {note && <p className="text-xs text-muted-foreground">{note}</p>}
          </div>
          {side}
        </div>
      )}
      {pad ? <div className="flex flex-col gap-4 p-3">{children}</div> : children}
    </Card>
  )
}

export function Nothing({ children, action }: { children: ReactNode; action?: ReactNode }) {
  return (
    <EmptyBox className="py-12">
      <EmptyDescription>{children}</EmptyDescription>
      {action && <EmptyContent>{action}</EmptyContent>}
    </EmptyBox>
  )
}

export const Loading = () => (
  <p className="flex flex-col items-center gap-3 px-3 py-16 text-muted-foreground">
    <Spinner className="size-9 text-strong" />
    正在加载
  </p>
)

export function Failed({ error, reset }: ErrorComponentProps) {
  const router = useRouter()
  // 不是后端说的错，就是页面自己出了错。常见的是网关升级了，而页面还是升级前打开的，重新打开才有用。
  const broken = !(error instanceof Failure)
  const again = () => {
    if (broken) return location.reload()
    reset()
    router.invalidate()
  }
  const denied = error instanceof Denial
  useEffect(() => {
    if (!denied) console.error(error)
  }, [error, denied])
  if (denied) return <Nothing action={<Button variant="outline" render={<Link to="/" />}>返回首页</Button>}>无权访问该页面，请联系管理员。</Nothing>
  return (
    <div className="flex w-full max-w-3xl flex-col items-start gap-3 p-3 md:px-4">
      <Notice kind="bad">{broken ? "页面出错，请刷新页面。" : error.message}</Notice>
      <Button variant="outline" onClick={again}>
        {broken ? "刷新" : "重试"}
      </Button>
    </div>
  )
}

export const Missing = () => (
  <Nothing action={<Button variant="outline" render={<Link to="/" />}>返回首页</Button>}>页面不存在</Nothing>
)
