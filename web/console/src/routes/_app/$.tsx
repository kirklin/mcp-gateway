import { createFileRoute } from "@tanstack/react-router"

import { Missing } from "@/components/page"

// 地址写错时也保留菜单
export const Route = createFileRoute("/_app/$")({ component: Missing })
