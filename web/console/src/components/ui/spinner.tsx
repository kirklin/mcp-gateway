import { cn } from "cn"
import { useEffect, useRef } from "react"

import { edge, phase, wave } from "@/lib/wave"

const still = wave(0)

// 标志里的 M 流动起来，就是加载动画。颜色跟着文字走。系统设置了减少动态效果时不流动，只是明暗变化。
function Spinner({ className, ...props }: React.ComponentProps<"svg">) {
  const path = useRef<SVGPathElement>(null)
  useEffect(() => {
    if (matchMedia("(prefers-reduced-motion: reduce)").matches) return
    let id = requestAnimationFrame(function draw(now) {
      path.current?.setAttribute("d", wave(phase(now))) // 用同一个时钟，页面上几处加载动画步调一致
      id = requestAnimationFrame(draw)
    })
    return () => cancelAnimationFrame(id)
  }, [])
  return (
    <svg data-slot="spinner" role="status" aria-label="正在加载" viewBox="-32 -32 64 64" fill="currentColor" stroke="currentColor" strokeWidth={edge} strokeLinejoin="round" className={cn("size-4 motion-reduce:animate-pulse", className)} {...props}>
      <path ref={path} d={still} />
    </svg>
  )
}

export { Spinner }
