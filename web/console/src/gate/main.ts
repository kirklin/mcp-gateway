// 登录和注册页的脚本：画右边的图；提交、在登录和注册之间切换时只换左边，图一直流着；密码可以显示出来。
// 没有它，表单和链接照样能用。
import { edge, phase, wave } from "../lib/wave.ts"
import { art } from "./art.ts"

const canvas = document.querySelector<HTMLCanvasElement>(".gate-art canvas")
const wide = matchMedia("(min-width: 64rem)") // 和样式里的 lg 一致。手机上只有表单，图不用算
let scene: ReturnType<typeof art> = null
const light = () => {
  if (!canvas || !wide.matches || scene) return
  try {
    scene = art(canvas)
  } catch (e) {
    console.error(e) // 图只是装饰，出错也不能影响表单
  }
  canvas.hidden = !scene // 画不了就露出后面的网格
}
light()
wide.addEventListener("change", light)

const eye = '<path d="M2 12s3.6-7 10-7 10 7 10 7-3.6 7-10 7S2 12 2 12Z"/><circle cx="12" cy="12" r="3"/>'
function peek(input: HTMLInputElement) {
  const button = document.createElement("button")
  const show = (on: boolean) => {
    input.type = on ? "text" : "password"
    button.setAttribute("aria-pressed", String(on))
    button.title = on ? "隐藏密码" : "显示密码"
    button.innerHTML = `<svg viewBox="0 0 24 24" aria-hidden="true">${eye}${on ? "" : '<path d="M4 20 20 4"/>'}</svg>`
  }
  button.type = "button"
  button.className = "peek"
  button.setAttribute("aria-label", "显示密码")
  button.setAttribute("aria-controls", input.id)
  button.onclick = () => show(input.type === "password")
  show(false)
  input.after(button)
  input.form?.addEventListener("submit", () => show(false)) // 提交前改回去，浏览器才会记成密码
}

// 按钮换成加载动画，返回的函数把它换回来
function busy(button: HTMLButtonElement) {
  const text = button.textContent
  button.disabled = true
  button.innerHTML = `<svg viewBox="-32 -32 64 64" role="status" aria-label="正在提交"><path stroke-width="${edge}" d="${wave(0)}"/></svg>`
  const mark = button.querySelector("path")!
  if (!matchMedia("(prefers-reduced-motion: reduce)").matches)
    requestAnimationFrame(function draw(now) {
      mark.setAttribute("d", wave(phase(now)))
      if (mark.isConnected) requestAnimationFrame(draw)
    })
  return () => {
    button.disabled = false
    button.textContent = text
  }
}

// 把服务器返回的网页的左边换上来。不是登录和注册页就返回 false
async function swap(res: Response) {
  const page = new DOMParser().parseFromString(await res.text(), "text/html")
  const main = page.querySelector("main")
  if (!main || !page.body.classList.contains("gate")) return false
  document.querySelector("main")!.replaceWith(main)
  document.title = page.title
  setup(main)
  main.querySelector<HTMLElement>("[autofocus]")?.focus()
  return true
}

function setup(main: HTMLElement) {
  main.querySelectorAll<HTMLInputElement>("input[type=password]").forEach(peek)
  const form = main.querySelector("form")
  form?.addEventListener("submit", async (e) => {
    e.preventDefault()
    const button = form.querySelector<HTMLButtonElement>("button:not([type])")!
    if (button.disabled) return
    const body = new URLSearchParams([...new FormData(form)].map(([k, v]) => [k, String(v)]))
    const reset = busy(button)
    scene?.hurry(true)
    try {
      const res = await fetch(form.action, { method: "POST", body, redirect: "manual" })
      if (res.type === "opaqueredirect") return location.assign(body.get("next") || "/") // 登录成功
      if (!(await swap(res))) form.submit()
    } catch {
      reset()
      const note = main.querySelector(".note") ?? document.createElement("p")
      note.className = "note bad"
      note.role = "alert"
      note.textContent = "无法连接网关，请稍后重试。"
      form.before(note)
    }
    scene?.hurry(false)
  })
  for (const link of main.querySelectorAll<HTMLAnchorElement>("a[data-swap]"))
    link.addEventListener("click", async (e) => {
      if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
      e.preventDefault()
      const res = await fetch(link.href).catch(() => null)
      if (!res || res.redirected || !(await swap(res))) return location.assign(link.href)
      history.pushState(null, "", link.href)
    })
}

setup(document.querySelector("main")!)
addEventListener("popstate", () => location.reload())
addEventListener("pageshow", (e) => e.persisted && location.reload()) // 登录后再退回来，看看是不是已经登录了
