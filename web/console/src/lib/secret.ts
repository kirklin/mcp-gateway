// 添加后要跳到另一个页面才显示密钥。只放在内存里，取走就没有了。
let kept: { id: string; secret: string } | null = null

export const keepSecret = (id: string, secret: string) => {
  kept = secret ? { id, secret } : null
}

export function takeSecret(id: string) {
  const secret = kept?.id === id ? kept.secret : ""
  kept = null
  return secret
}
