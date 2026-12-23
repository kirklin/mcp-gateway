import { Act } from "@/components/bits"

export const More = ({ p }: { p: { more: boolean; busy: boolean; next: () => Promise<void> } }) =>
  p.more && (
    <p className="flex justify-center border-t p-2">
      <Act variant="outline" size="sm" disabled={p.busy} run={p.next}>
        加载更多
      </Act>
    </p>
  )
