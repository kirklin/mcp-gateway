// 登录页右边的图：一股水流穿过一个小方块，在后面卷出一串漩涡。方块是网关，左边汇进来的点是请求。
// 画面不是素材，是在显卡上实时解流体的方程（不可压缩的 Navier–Stokes）算出来的，每次都不一样。
//   速度  先顺着自己流动，再加上方块后面来回摆的力，最后解一次压力，让流进和流出相等
//   颜料  从方块这一个点流出，跟着速度走，画成轮廓和等高线
//   点    从左边一排排放出来，汇向方块；几个空心的小方块跟着水流转
// 刚打开时按顺序画出来：网格从边上长出来，点从方块往外亮，轮廓一段段描出来，最后填色。水流一直是正常的速度。
// 窗口变大变小时只换看到的范围，水流接着流，不重新来。

type Target = { tex: WebGLTexture; buf: WebGLFramebuffer; w: number; h: number }
type Pair = { now: Target; next: Target }
type Values = Record<string, number | readonly number[] | WebGLTexture>

const lanes = 76 // 一共放多少排点
const slots = 120 // 每排多少颗
const life = 15 // 一颗点从放出来到收回去，多少秒
const begin = { dots: 1, outline: 2, fill: 4 } // 打开后第几秒开始画

const head = `#version 300 es
precision highp float;
precision highp int;
precision highp sampler2D;
uniform float asp, time, dt;
uniform vec2 gate, dir;
const float U = .075;
float hash(vec2 p) { p = fract(p * vec2(123.34, 456.21)); p += dot(p, p + 45.32); return fract(p.x * p.y); }
float noise(vec2 p) {
  vec2 i = floor(p), f = fract(p); f = f * f * (3. - 2. * f);
  return mix(mix(hash(i), hash(i + vec2(1, 0)), f.x), mix(hash(i + vec2(0, 1)), hash(i + vec2(1, 1)), f.x), f.y);
}
float fbm(vec2 p) { return noise(p) * .55 + noise(p * 2.03 + 7.1) * .28 + noise(p * 4.1 + 3.7) * .17; }
`
const quad = `#version 300 es
out vec2 uv;
void main() { uv = vec2((gl_VertexID << 1) & 2, gl_VertexID & 2); gl_Position = vec4(uv * 2. - 1., 0, 1); }`

// 三次插值，颜料流很久也不会糊
const cubic = `
vec4 cubic(sampler2D s, vec2 uv) {
  vec2 n = vec2(textureSize(s, 0)), p = uv * n - .5, i = floor(p), f = p - i;
  vec2 a = f * (-.5 + f * (1. - .5 * f)), b = 1. + f * f * (-2.5 + 1.5 * f), c = f * (.5 + f * (2. - 1.5 * f)), d = f * f * (-.5 + .5 * f), m = b + c;
  vec2 x = (i - .5) / n, y = (i + .5 + c / m) / n, z = (i + 2.5) / n;
  return (texture(s, vec2(y.x, x.y)) * a.y + texture(s, vec2(y.x, y.y)) * m.y + texture(s, vec2(y.x, z.y)) * d.y) * m.x
    + texture(s, vec2(x.x, y.y)) * a.x * m.y + texture(s, vec2(z.x, y.y)) * d.x * m.y;
}`

const shaders = {
  // 速度顺着自己流动，加上方块后面来回摆的力
  flow: `in vec2 uv; out vec4 o; uniform sampler2D vel;
void main() {
  vec2 k = vec2(asp, 1), p = uv * k, v = texture(vel, uv - dt * texture(vel, uv).xy / k).xy, e = 1. / vec2(textureSize(vel, 0));
  vec2 c = texture(vel, uv).xy, l = texture(vel, uv - vec2(e.x, 0)).xy, r = texture(vel, uv + vec2(e.x, 0)).xy, b = texture(vel, uv - vec2(0, e.y)).xy, t = texture(vel, uv + vec2(0, e.y)).xy;
  v += .05 * (l + r + b + t - 4. * c); // 一点点粘性，不然相邻两格会一正一负地抖，画出来是锯齿
  float w = (r.y - l.y - t.x + b.x) * .5 / e.y; // 转得多急，后面三处要用
  vec2 q = p - gate - dir * .075;
  float s = .072, g = exp(-dot(q, q) / (2. * s * s)), beat = sin(time * 1.02) + .35 * sin(time * 1.73 + 1.);
  v += dt * .46 * beat * g * vec2(-q.y, q.x) / s;
  v += dt * .06 * g * dir;
  float wall = smoothstep(.0, .06, min(min(uv.x, 1. - uv.x), min(uv.y, 1. - uv.y)));
  v = mix(v, U * dir, 1. - exp(-dt * mix(3., .05, wall)));
  o = vec4(v, w, 1);
}`,
  gap: `in vec2 uv; out vec4 o; uniform sampler2D vel;
void main() {
  vec2 e = 1. / vec2(textureSize(vel, 0));
  o = vec4(.5 * (texture(vel, uv + vec2(e.x, 0)).x - texture(vel, uv - vec2(e.x, 0)).x + texture(vel, uv + vec2(0, e.y)).y - texture(vel, uv - vec2(0, e.y)).y), 0, 0, 1);
}`,
  press: `in vec2 uv; out vec4 o; uniform sampler2D prs, gap;
void main() {
  vec2 e = 1. / vec2(textureSize(prs, 0));
  o = vec4(.25 * (texture(prs, uv + vec2(e.x, 0)).x + texture(prs, uv - vec2(e.x, 0)).x + texture(prs, uv + vec2(0, e.y)).x + texture(prs, uv - vec2(0, e.y)).x - texture(gap, uv).x), 0, 0, 1);
}`,
  even: `in vec2 uv; out vec4 o; uniform sampler2D prs, vel;
void main() {
  vec2 e = 1. / vec2(textureSize(prs, 0)); vec4 v = texture(vel, uv);
  v.xy -= .5 * vec2(texture(prs, uv + vec2(e.x, 0)).x - texture(prs, uv - vec2(e.x, 0)).x, texture(prs, uv + vec2(0, e.y)).x - texture(prs, uv - vec2(0, e.y)).x);
  o = v;
}`,
  // 颜料：r 有没有，g 流出来的时候是第几层，b 流了多久
  dye: `in vec2 uv; out vec4 o; uniform sampler2D vel, ink; ${cubic}
void main() {
  vec2 k = vec2(asp, 1), p = uv * k, v = texture(vel, uv).xy;
  // 很小的扰动，让边缘像海岸线
  float a = fbm(p * 21. + time * .13), b = fbm(p * 21. + vec2(.5, 0) + time * .13), c = fbm(p * 21. + vec2(0, .5) + time * .13);
  v += .026 * vec2(c - a, a - b) * smoothstep(.02, .2, length(p - gate));
  // 颜料只从方块这一个点出来：离方块近的地方往外推，几缕细丝从尖头开始越走越宽
  vec2 q = p - gate; float l = length(q); vec2 away = q / max(l, .001);
  v += .15 * exp(-l / .055) * away;
  vec3 d = clamp(cubic(ink, uv - dt * v / k).rgb, 0., 40.);
  d.r = clamp(d.r + dt * 9. * d.r * (1. - d.r) * (d.r - .41), 0., 1.);
  d.b += dt;
  // 转得急的地方，颜料会自己翻上来一些
  float spin = smoothstep(.55, 1.5, abs(texture(vel, uv).z)), up = smoothstep(.55, .60, fbm(p * 30. + vec2(3., time * .08)));
  d.r = min(1., d.r + dt * 1.1 * spin * up);
  float n = fbm(away * 2.6 + vec2(11., time * .55)), ahead = dot(away, dir), side = dot(away, vec2(-dir.y, dir.x));
  float on = smoothstep(.018, .013, l);
  d = mix(d, vec3(smoothstep(.42, .48, n) * smoothstep(-.5, .0, ahead), .5 + side * .5, 0), on * min(1., dt * 40.));
  o = vec4(d, 1);
}`,
  // 点：xy 位置，z 转了多少，w 放出来多久
  dots: `in vec2 uv; out vec4 o; uniform sampler2D vel, was; uniform float fresh;
void main() {
  ivec2 i = ivec2(gl_FragCoord.xy); vec4 s = texelFetch(was, i, 0);
  float lane = (float(i.y) + .5) / ${lanes}. * 2. - 1.;
  vec2 side = vec2(-dir.y, dir.x), seed = gate - dir * .62 + side * lane * 1.05;
  if (fresh > .5) s = vec4(-9, -9, 0, -(float(i.x) + .5 * float(i.y & 1)) / ${slots}. * ${life}.);
  float was0 = s.w; s.w += dt;
  if (was0 < 0. && s.w >= 0. || s.w > ${life}.) { s.w = s.w > ${life}. ? s.w - ${life}. : s.w; s.xy = seed + dir * U * s.w; s.z = 0.; }
  vec2 k = vec2(asp, 1), q = s.xy - gate; float r = dot(q, q);
  if (s.x > -8.) {
    vec4 v = texture(vel, clamp(s.xy / k, 0., 1.));
    float l = sqrt(r); s.xy += dt * (v.xy * mix(.1, 1., smoothstep(.02, .22, l)) - (.012 + .06 * smoothstep(.0, .25, l)) * exp(-l * 1.8) * q / (l + .004));
    s.z += dt * v.z * .5;
    if (r < .0002) s.xy = vec2(-9);
  }
  o = s;
}`,
  paint: `in vec2 uv; out vec4 o; uniform sampler2D ink, vel; uniform float cell, px, show; uniform vec2 off, vis; ${cubic}
const vec3 blue = vec3(.039, .478, 1.), pale = vec3(.80, .90, 1.);
float rule(float x, float w) { return 1. - smoothstep(w, w + 1., abs(fract(x / cell + .5) - .5) * cell / px); }
void main() {
  vec2 p = off + uv * vis, q = p - gate, at = p / vec2(asp, 1); float x = dot(q, dir), y = dot(q, vec2(-dir.y, dir.x));
  vec3 d = cubic(ink, at).rgb; float speed = length(texture(vel, at).xy);
  // 离方块近的先画，同样远近的再错开一些，所以轮廓是一段段描出来的
  float late = length(q) * 1.9 + (fbm(p * 5.5 + 3.) - .3) * 3.4;
  float drawn = smoothstep(.0, .12, show - ${begin.outline}. - late), filled = smoothstep(.0, 1.6, show - ${begin.fill}. - late);
  // 网格只在没有水流的地方露出来
  float wet = 0.; for (int i = 0; i < 8; i++) { float a = float(i) * .785; wet += textureLod(ink, at + .05 * vec2(cos(a) / asp, sin(a)), 0.).r; }
  float far = smoothstep(.10, .34, abs(y) - .10 * x) * smoothstep(-.10, .22, x);
  vec2 g = q / cell, n = floor(g + .5), reach = show * .8 - .9 * vec2(hash(vec2(n.x, 7.)), hash(vec2(3., n.y)));
  float lines = max(rule(q.x, .0) * smoothstep(.0, .05, reach.x - uv.y), rule(q.y, .0) * smoothstep(.0, .05, reach.y - (1. - uv.x)));
  vec3 c = vec3(.017, .019, .024) + vec3(.62, .74, .92) * lines * .42 * far * (1. - min(1., wet * .5) * drawn);
  float edge = max(fwidth(d.r), .012), t = d.r - .46, inside = smoothstep(-edge, edge, t);
  float f = d.g * 18. + d.b * 1.3 + speed * 36., w = fwidth(f);
  float ring = (1. - smoothstep(.0, 1.25, abs(fract(f) - .5) / w - .15)) * smoothstep(.55, .2, w);
  float lit = clamp(speed * 5.2 - .12, 0., 1.);
  vec3 body = mix(blue * .20, blue * .98, lit * lit * .8 + .2 * d.g);
  body = mix(body, mix(blue, pale, .55), ring * .62);
  body = mix(body, pale, .35 * smoothstep(.75, 1., lit));
  c = mix(c, body, inside * filled);
  c = mix(c, pale, drawn * (1. - smoothstep(.7, 1.7, abs(t) / edge)));
  o = vec4(c, 1);
}`,
}
const point = `uniform sampler2D was; uniform float show, size; uniform vec2 off, vis; uniform int every; out float bright, turn, on;
void main() {
  int i = gl_VertexID * every + every / 3; vec4 s = texelFetch(was, ivec2(i % ${slots}, i / ${slots}), 0);
  gl_Position = s.x < -8. ? vec4(9, 9, 9, 1) : vec4((s.xy - off) / vis * 2. - 1., 0, 1);
  bright = smoothstep(.55, .0, length(s.xy - gate)); turn = s.z; gl_PointSize = size;
  on = smoothstep(.0, .5, show - ${begin.dots}. - length(s.xy - gate) * 2.2 - (every > 1 ? 1.5 : .6) * hash(vec2(i, 1)));
}`
const dot = `in float bright, turn, on; out vec4 o; uniform float size;
void main() {
  vec2 q = gl_PointCoord - .5;
  if (size < 8.) { o = vec4(vec3(.80, .90, 1.), 1) * (.34 + .66 * bright) * smoothstep(.5, .28, length(q)) * on; return; }
  q = mat2(cos(turn), -sin(turn), sin(turn), cos(turn)) * q; float m = max(abs(q.x), abs(q.y)) * size;
  if (m > size * .34) discard;
  o = vec4(m > size * .34 - size / 9. ? vec3(.80, .90, 1.) : vec3(.02), 1) * on;
}`

/** 画在 canvas 上。显卡不支持时返回 null，那里只剩一片网格。 */
export function art(canvas: HTMLCanvasElement) {
  const g = canvas.getContext("webgl2", { alpha: false, antialias: false, powerPreference: "low-power", failIfMajorPerformanceCaveat: true, preserveDrawingBuffer: true })
  if (!g?.getExtension("EXT_color_buffer_float")) return null
  g.getExtension("OES_texture_float_linear")

  const build = (vertex: string, fragment: string) => {
    const p = g.createProgram()
    for (const [kind, text] of [[g.VERTEX_SHADER, vertex], [g.FRAGMENT_SHADER, head + fragment]] as const) {
      const s = g.createShader(kind)!
      g.shaderSource(s, text)
      g.compileShader(s)
      if (!g.getShaderParameter(s, g.COMPILE_STATUS)) throw new Error(g.getShaderInfoLog(s) ?? "")
      g.attachShader(p, s)
    }
    g.linkProgram(p)
    if (!g.getProgramParameter(p, g.LINK_STATUS)) throw new Error(g.getProgramInfoLog(p) ?? "")
    return p
  }
  const run = Object.fromEntries(Object.entries(shaders).map(([k, f]) => [k, build(quad, f)])) as Record<keyof typeof shaders, WebGLProgram>
  const points = build(head + point, dot)
  g.bindVertexArray(g.createVertexArray())

  const target = (w: number, h: number, wide = false): Target => {
    const [tex, buf] = [g.createTexture(), g.createFramebuffer()]
    g.bindTexture(g.TEXTURE_2D, tex)
    g.texImage2D(g.TEXTURE_2D, 0, wide ? g.RGBA32F : g.RGBA16F, w, h, 0, g.RGBA, g.FLOAT, null)
    for (const k of [g.TEXTURE_MIN_FILTER, g.TEXTURE_MAG_FILTER]) g.texParameteri(g.TEXTURE_2D, k, wide ? g.NEAREST : g.LINEAR)
    for (const k of [g.TEXTURE_WRAP_S, g.TEXTURE_WRAP_T]) g.texParameteri(g.TEXTURE_2D, k, g.CLAMP_TO_EDGE)
    g.bindFramebuffer(g.FRAMEBUFFER, buf)
    g.framebufferTexture2D(g.FRAMEBUFFER, g.COLOR_ATTACHMENT0, g.TEXTURE_2D, tex, 0)
    return { tex, buf, w, h }
  }
  const pair = (w: number, h: number, wide?: boolean): Pair => ({ now: target(w, h, wide), next: target(w, h, wide) })
  const free = (t: Target) => (g.deleteTexture(t.tex), g.deleteFramebuffer(t.buf))

  let [asp, time, speed, last, warm, burst, show] = [1, 0, 1, 0, 0, 4, 0]
  let gate: readonly number[] = [0.4, 0.62]
  let dir: readonly number[] = [1, 0]
  let going = false
  let touched = performance.now()
  let field: null | { vel: Pair; prs: Pair; gap: Target; ink: Pair; dots: Pair } = null

  const use = (p: WebGLProgram, to: Target | null, v: Values) => {
    g.useProgram(p)
    let unit = 0
    for (const [k, x] of Object.entries({ asp, time, gate, dir, ...v })) {
      const at = g.getUniformLocation(p, k)
      if (typeof x === "number") k === "every" ? g.uniform1i(at, x) : g.uniform1f(at, x)
      else if (Array.isArray(x)) g.uniform2f(at, x[0], x[1])
      else {
        g.activeTexture(g.TEXTURE0 + unit)
        g.bindTexture(g.TEXTURE_2D, x as WebGLTexture)
        g.uniform1i(at, unit++)
      }
    }
    g.bindFramebuffer(g.FRAMEBUFFER, to?.buf ?? null)
    g.viewport(0, 0, to?.w ?? canvas.width, to?.h ?? canvas.height)
  }
  const pass = (p: WebGLProgram, to: Target | null, v: Values) => (use(p, to, v), g.drawArrays(g.TRIANGLES, 0, 3))
  const swap = (p: WebGLProgram, on: Pair, v: Values) => {
    pass(p, on.next, v)
    ;[on.now, on.next] = [on.next, on.now]
  }

  function step(dt: number, fresh = 0) {
    const { vel, prs, gap, ink, dots } = field!
    time += dt
    swap(run.flow, vel, { vel: vel.now.tex, dt })
    pass(run.gap, gap, { vel: vel.now.tex })
    for (let i = 0; i < (warm > 0 ? 14 : 22); i++) swap(run.press, prs, { prs: prs.now.tex, gap: gap.tex })
    swap(run.even, vel, { vel: vel.now.tex, prs: prs.now.tex })
    swap(run.dye, ink, { vel: vel.now.tex, ink: ink.now.tex, dt })
    swap(run.dots, dots, { vel: vel.now.tex, was: dots.now.tex, dt, fresh })
  }
  function draw() {
    const { vel, ink, dots } = field!
    const k = canvas.height / canvas.clientHeight
    // 看到的是哪一块。方块在画面里的位置不变，窄了就裁掉两边，太宽就放大一点
    const view = canvas.width / canvas.height
    const zoom = Math.max(1, view / asp)
    const vis = [view / zoom, 1 / zoom]
    const off = [gate[0] * (1 - vis[0] / asp), gate[1] * (1 - vis[1])]
    pass(run.paint, null, { ink: ink.now.tex, vel: vel.now.tex, off, vis, show, cell: 44 / canvas.clientHeight / zoom, px: 1 / canvas.height / zoom })
    g!.enable(g!.BLEND)
    g!.blendFunc(g!.ONE, g!.ONE_MINUS_SRC_ALPHA)
    for (const [every, size] of [[1, 2.6], [797, 15]]) {
      use(points, null, { was: dots.now.tex, off, vis, show, every, size: size * k })
      g!.drawArrays(g!.POINTS, 0, Math.floor((lanes * slots) / every))
    }
    g!.disable(g!.BLEND)
    const half = Math.round(9 * k * Math.min(1, show * 3))
    g!.enable(g!.SCISSOR_TEST)
    g!.scissor(Math.round((gate[0] / asp) * canvas.width) - half, Math.round(gate[1] * canvas.height) - half, half * 2, half * 2)
    g!.clearColor(0.92, 0.96, 1, 1)
    g!.clear(g!.COLOR_BUFFER_BIT)
    g!.disable(g!.SCISSOR_TEST)
  }

  const still = matchMedia("(prefers-reduced-motion: reduce)")

  // 只在打开时算一次尺寸。之后窗口变宽到差太多，才换一块更宽的重新画
  function lay() {
    const { clientWidth: w, clientHeight: h } = canvas
    if (!w || !h) return
    const k = Math.min(2, devicePixelRatio || 1)
    const size = [Math.round(w * k), Math.round(h * k)]
    if (canvas.width !== size[0] || canvas.height !== size[1]) [canvas.width, canvas.height] = size
    if (field && w / h < asp * 1.8) {
      draw()
      return start()
    }
    if (field) for (const t of [field.vel.now, field.vel.next, field.prs.now, field.prs.next, field.gap, field.ink.now, field.ink.next, field.dots.now, field.dots.next]) free(t)
    asp = w / h
    const flat = asp > 1.6 // 特别宽的屏幕，水平流过去
    gate = flat ? [asp * 0.3, 0.52] : [asp * 0.4, 0.8]
    dir = flat ? [1, 0] : [Math.cos(1), -Math.sin(1)]
    const [n, m] = [208, Math.min(860, Math.round(h * k * 0.7))]
    const wide = (y: number) => [Math.round(y * asp), y] as const
    field = { vel: pair(...wide(n)), prs: pair(...wide(n)), gap: target(...wide(n)), ink: pair(...wide(m)), dots: pair(slots, lanes, true) }
    time = Math.random() * 60
    step(1 / 60, 1)
    warm = 360
    show = 0
    start()
  }
  let batch: WebGLSync | null = null // 上一批交给显卡的计算
  function tick(now: number) {
    // 显卡还没做完上一批，再给它只会让画面排在后面
    if (batch && g!.getSyncParameter(batch, g!.SYNC_STATUS) !== g!.SIGNALED) return void requestAnimationFrame(tick)
    const dt = Math.min(1 / 10, Math.max(1 / 240, (now - last) / 1000))
    last = now
    if (field) {
      if (warm > 0) {
        // 先在后台算出已经流了一阵的样子，这时画面上只有网格在长。一批算多少看显卡有多快
        burst = Math.min(24, Math.max(1, Math.round(burst * Math.min(2, 0.045 / dt))))
        for (let i = 0; i < burst && warm > 0; i++, warm--) step(1 / 40) // 步子再大，颜料边上会出锯齿
      } else step(Math.min(1 / 30, dt) * speed)
      show = warm > 0 ? Math.min(begin.dots, show + dt) : still.matches ? 99 : show + dt
      draw()
      g!.deleteSync(batch)
      batch = g!.fenceSync(g!.SYNC_GPU_COMMANDS_COMPLETE, 0)
      g!.flush()
    }
    // 窗口窄了图会收起来，五分钟没人动就停下，都不用再算
    going = !!field && canvas.clientWidth > 0 && (warm > 0 || (!still.matches && now - touched < 300_000))
    if (going) requestAnimationFrame(tick)
  }
  const start = () => {
    if (going || (still.matches && warm <= 0)) return
    going = true
    requestAnimationFrame(tick)
  }
  for (const kind of ["pointermove", "keydown", "focus"])
    addEventListener(kind, () => {
      touched = performance.now()
      start()
    })
  new ResizeObserver(lay).observe(canvas)
  still.addEventListener("change", start)
  canvas.addEventListener("webglcontextlost", () => {
    field = batch = null
    canvas.hidden = true
  })
  return { hurry: (on: boolean) => void (speed = on ? 2.4 : 1) }
}
