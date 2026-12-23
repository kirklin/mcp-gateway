import type { ReactNode } from "react"

import { Copy, Notice } from "@/components/bits"

// Once 显示只出现一次的密钥或令牌。
export const Once = ({ title, text, children }: { title: ReactNode; text: string; children?: ReactNode }) => (
  <Notice kind="good">
    <span>{title}仅显示一次，请立即保存。</span>
    <div className="text-foreground">
      <Copy label="密钥" text={text} />
    </div>
    {children && <span className="text-xs">{children}</span>}
  </Notice>
)
