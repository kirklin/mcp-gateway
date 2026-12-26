var e=6.5,t=Math.PI/2;function n(t){let n=(e,n)=>[27*Math.sin(e),17*Math.cos(4*(e-t))+n],r=e=>[27*Math.cos(e),-68*Math.sin(4*(e-t))],i=(e,t)=>`${+e.toFixed(1)} ${+t.toFixed(1)}`,a=(e,t,a)=>{let o=``;for(let s=0;s<12;s++,e+=a){let[s,c,l,u]=[n(e,t),n(e+a,t),r(e),r(e+a)];o+=`C${i(s[0]+l[0]*a/3,s[1]+l[1]*a/3)} ${i(c[0]-u[0]*a/3,c[1]-u[1]*a/3)} ${i(...c)}`}return o},o=Math.PI/2;return`M${i(...n(-o,-6.5))}${a(-o,-6.5,Math.PI/12)}L${i(...n(o,e))}${a(o,e,-Math.PI/12)}z`}function r(e,n=1600){let r=e%n/n;return t*(r-.7*Math.sin(2*Math.PI*r)/(2*Math.PI))}var i=76,a=120,o={dots:1,outline:2,fill:4},s=`#version 300 es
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
`,c=`#version 300 es
out vec2 uv;
void main() { uv = vec2((gl_VertexID << 1) & 2, gl_VertexID & 2); gl_Position = vec4(uv * 2. - 1., 0, 1); }`,l=`
vec4 cubic(sampler2D s, vec2 uv) {
  vec2 n = vec2(textureSize(s, 0)), p = uv * n - .5, i = floor(p), f = p - i;
  vec2 a = f * (-.5 + f * (1. - .5 * f)), b = 1. + f * f * (-2.5 + 1.5 * f), c = f * (.5 + f * (2. - 1.5 * f)), d = f * f * (-.5 + .5 * f), m = b + c;
  vec2 x = (i - .5) / n, y = (i + .5 + c / m) / n, z = (i + 2.5) / n;
  return (texture(s, vec2(y.x, x.y)) * a.y + texture(s, vec2(y.x, y.y)) * m.y + texture(s, vec2(y.x, z.y)) * d.y) * m.x
    + texture(s, vec2(x.x, y.y)) * a.x * m.y + texture(s, vec2(z.x, y.y)) * d.x * m.y;
}`,u={flow:`in vec2 uv; out vec4 o; uniform sampler2D vel;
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
}`,gap:`in vec2 uv; out vec4 o; uniform sampler2D vel;
void main() {
  vec2 e = 1. / vec2(textureSize(vel, 0));
  o = vec4(.5 * (texture(vel, uv + vec2(e.x, 0)).x - texture(vel, uv - vec2(e.x, 0)).x + texture(vel, uv + vec2(0, e.y)).y - texture(vel, uv - vec2(0, e.y)).y), 0, 0, 1);
}`,press:`in vec2 uv; out vec4 o; uniform sampler2D prs, gap;
void main() {
  vec2 e = 1. / vec2(textureSize(prs, 0));
  o = vec4(.25 * (texture(prs, uv + vec2(e.x, 0)).x + texture(prs, uv - vec2(e.x, 0)).x + texture(prs, uv + vec2(0, e.y)).x + texture(prs, uv - vec2(0, e.y)).x - texture(gap, uv).x), 0, 0, 1);
}`,even:`in vec2 uv; out vec4 o; uniform sampler2D prs, vel;
void main() {
  vec2 e = 1. / vec2(textureSize(prs, 0)); vec4 v = texture(vel, uv);
  v.xy -= .5 * vec2(texture(prs, uv + vec2(e.x, 0)).x - texture(prs, uv - vec2(e.x, 0)).x, texture(prs, uv + vec2(0, e.y)).x - texture(prs, uv - vec2(0, e.y)).x);
  o = v;
}`,dye:`in vec2 uv; out vec4 o; uniform sampler2D vel, ink; ${l}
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
}`,dots:`in vec2 uv; out vec4 o; uniform sampler2D vel, was; uniform float fresh;
void main() {
  ivec2 i = ivec2(gl_FragCoord.xy); vec4 s = texelFetch(was, i, 0);
  float lane = (float(i.y) + .5) / ${i}. * 2. - 1.;
  vec2 side = vec2(-dir.y, dir.x), seed = gate - dir * .62 + side * lane * 1.05;
  if (fresh > .5) s = vec4(-9, -9, 0, -(float(i.x) + .5 * float(i.y & 1)) / ${a}. * 15.);
  float was0 = s.w; s.w += dt;
  if (was0 < 0. && s.w >= 0. || s.w > 15.) { s.w = s.w > 15. ? s.w - 15. : s.w; s.xy = seed + dir * U * s.w; s.z = 0.; }
  vec2 k = vec2(asp, 1), q = s.xy - gate; float r = dot(q, q);
  if (s.x > -8.) {
    vec4 v = texture(vel, clamp(s.xy / k, 0., 1.));
    float l = sqrt(r); s.xy += dt * (v.xy * mix(.1, 1., smoothstep(.02, .22, l)) - (.012 + .06 * smoothstep(.0, .25, l)) * exp(-l * 1.8) * q / (l + .004));
    s.z += dt * v.z * .5;
    if (r < .0002) s.xy = vec2(-9);
  }
  o = s;
}`,paint:`in vec2 uv; out vec4 o; uniform sampler2D ink, vel; uniform float cell, px, show; uniform vec2 off, vis; ${l}
const vec3 blue = vec3(.039, .478, 1.), pale = vec3(.80, .90, 1.);
float rule(float x, float w) { return 1. - smoothstep(w, w + 1., abs(fract(x / cell + .5) - .5) * cell / px); }
void main() {
  vec2 p = off + uv * vis, q = p - gate, at = p / vec2(asp, 1); float x = dot(q, dir), y = dot(q, vec2(-dir.y, dir.x));
  vec3 d = cubic(ink, at).rgb; float speed = length(texture(vel, at).xy);
  // 离方块近的先画，同样远近的再错开一些，所以轮廓是一段段描出来的
  float late = length(q) * 1.9 + (fbm(p * 5.5 + 3.) - .3) * 3.4;
  float drawn = smoothstep(.0, .12, show - ${o.outline}. - late), filled = smoothstep(.0, 1.6, show - ${o.fill}. - late);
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
}`},d=`uniform sampler2D was; uniform float show, size; uniform vec2 off, vis; uniform int every; out float bright, turn, on;
void main() {
  int i = gl_VertexID * every + every / 3; vec4 s = texelFetch(was, ivec2(i % ${a}, i / ${a}), 0);
  gl_Position = s.x < -8. ? vec4(9, 9, 9, 1) : vec4((s.xy - off) / vis * 2. - 1., 0, 1);
  bright = smoothstep(.55, .0, length(s.xy - gate)); turn = s.z; gl_PointSize = size;
  on = smoothstep(.0, .5, show - ${o.dots}. - length(s.xy - gate) * 2.2 - (every > 1 ? 1.5 : .6) * hash(vec2(i, 1)));
}`,f=`in float bright, turn, on; out vec4 o; uniform float size;
void main() {
  vec2 q = gl_PointCoord - .5;
  if (size < 8.) { o = vec4(vec3(.80, .90, 1.), 1) * (.34 + .66 * bright) * smoothstep(.5, .28, length(q)) * on; return; }
  q = mat2(cos(turn), -sin(turn), sin(turn), cos(turn)) * q; float m = max(abs(q.x), abs(q.y)) * size;
  if (m > size * .34) discard;
  o = vec4(m > size * .34 - size / 9. ? vec3(.80, .90, 1.) : vec3(.02), 1) * on;
}`;function p(e){let t=e.getContext(`webgl2`,{alpha:!1,antialias:!1,powerPreference:`low-power`,failIfMajorPerformanceCaveat:!0,preserveDrawingBuffer:!0});if(!t?.getExtension(`EXT_color_buffer_float`))return null;t.getExtension(`OES_texture_float_linear`);let n=(e,n)=>{let r=t.createProgram();for(let[i,a]of[[t.VERTEX_SHADER,e],[t.FRAGMENT_SHADER,s+n]]){let e=t.createShader(i);if(t.shaderSource(e,a),t.compileShader(e),!t.getShaderParameter(e,t.COMPILE_STATUS))throw Error(t.getShaderInfoLog(e)??``);t.attachShader(r,e)}if(t.linkProgram(r),!t.getProgramParameter(r,t.LINK_STATUS))throw Error(t.getProgramInfoLog(r)??``);return r},r=Object.fromEntries(Object.entries(u).map(([e,t])=>[e,n(c,t)])),l=n(s+d,f);t.bindVertexArray(t.createVertexArray());let p=(e,n,r=!1)=>{let[i,a]=[t.createTexture(),t.createFramebuffer()];t.bindTexture(t.TEXTURE_2D,i),t.texImage2D(t.TEXTURE_2D,0,r?t.RGBA32F:t.RGBA16F,e,n,0,t.RGBA,t.FLOAT,null);for(let e of[t.TEXTURE_MIN_FILTER,t.TEXTURE_MAG_FILTER])t.texParameteri(t.TEXTURE_2D,e,r?t.NEAREST:t.LINEAR);for(let e of[t.TEXTURE_WRAP_S,t.TEXTURE_WRAP_T])t.texParameteri(t.TEXTURE_2D,e,t.CLAMP_TO_EDGE);return t.bindFramebuffer(t.FRAMEBUFFER,a),t.framebufferTexture2D(t.FRAMEBUFFER,t.COLOR_ATTACHMENT0,t.TEXTURE_2D,i,0),{tex:i,buf:a,w:e,h:n}},m=(e,t,n)=>({now:p(e,t,n),next:p(e,t,n)}),h=e=>(t.deleteTexture(e.tex),t.deleteFramebuffer(e.buf)),[g,_,v,y,b,x,S]=[1,0,1,0,0,4,0],C=[.4,.62],w=[1,0],T=!1,E=performance.now(),D=null,O=(n,r,i)=>{t.useProgram(n);let a=0;for(let[e,r]of Object.entries({asp:g,time:_,gate:C,dir:w,...i})){let i=t.getUniformLocation(n,e);typeof r==`number`?e===`every`?t.uniform1i(i,r):t.uniform1f(i,r):Array.isArray(r)?t.uniform2f(i,r[0],r[1]):(t.activeTexture(t.TEXTURE0+a),t.bindTexture(t.TEXTURE_2D,r),t.uniform1i(i,a++))}t.bindFramebuffer(t.FRAMEBUFFER,r?.buf??null),t.viewport(0,0,r?.w??e.width,r?.h??e.height)},k=(e,n,r)=>(O(e,n,r),t.drawArrays(t.TRIANGLES,0,3)),A=(e,t,n)=>{k(e,t.next,n),[t.now,t.next]=[t.next,t.now]};function j(e,t=0){let{vel:n,prs:i,gap:a,ink:o,dots:s}=D;_+=e,A(r.flow,n,{vel:n.now.tex,dt:e}),k(r.gap,a,{vel:n.now.tex});for(let e=0;e<(b>0?14:22);e++)A(r.press,i,{prs:i.now.tex,gap:a.tex});A(r.even,n,{vel:n.now.tex,prs:i.now.tex}),A(r.dye,o,{vel:n.now.tex,ink:o.now.tex,dt:e}),A(r.dots,s,{vel:n.now.tex,was:s.now.tex,dt:e,fresh:t})}function M(){let{vel:n,ink:i,dots:a}=D,o=e.height/e.clientHeight,s=e.width/e.height,c=Math.max(1,s/g),u=[s/c,1/c],d=[C[0]*(1-u[0]/g),C[1]*(1-u[1])];k(r.paint,null,{ink:i.now.tex,vel:n.now.tex,off:d,vis:u,show:S,cell:44/e.clientHeight/c,px:1/e.height/c}),t.enable(t.BLEND),t.blendFunc(t.ONE,t.ONE_MINUS_SRC_ALPHA);for(let[e,n]of[[1,2.6],[797,15]])O(l,null,{was:a.now.tex,off:d,vis:u,show:S,every:e,size:n*o}),t.drawArrays(t.POINTS,0,Math.floor(9120/e));t.disable(t.BLEND);let f=Math.round(9*o*Math.min(1,S*3));t.enable(t.SCISSOR_TEST),t.scissor(Math.round(C[0]/g*e.width)-f,Math.round(C[1]*e.height)-f,f*2,f*2),t.clearColor(.92,.96,1,1),t.clear(t.COLOR_BUFFER_BIT),t.disable(t.SCISSOR_TEST)}let N=matchMedia(`(prefers-reduced-motion: reduce)`),P=null;function F(n){if(P&&t.getSyncParameter(P,t.SYNC_STATUS)!==t.SIGNALED)return void requestAnimationFrame(F);let r=Math.min(.1,Math.max(1/240,(n-y)/1e3));if(y=n,D){if(b>0){x=Math.min(24,Math.max(1,Math.round(x*Math.min(2,.045/r))));for(let e=0;e<x&&b>0;e++,b--)j(.025)}else j(Math.min(1/30,r)*v);S=b>0?Math.min(o.dots,S+r):N.matches?99:S+r,M(),t.deleteSync(P),P=t.fenceSync(t.SYNC_GPU_COMMANDS_COMPLETE,0),t.flush()}(T=!!D&&e.clientWidth>0&&(b>0||!N.matches&&n-E<3e5))&&requestAnimationFrame(F)}let I=()=>{T||N.matches&&b<=0||(T=!0,requestAnimationFrame(F))};for(let e of[`pointermove`,`keydown`,`focus`])addEventListener(e,()=>{E=performance.now(),I()});return new ResizeObserver(function(){let{clientWidth:t,clientHeight:n}=e;if(!t||!n)return;let r=Math.min(2,devicePixelRatio||1),o=[Math.round(t*r),Math.round(n*r)];if((e.width!==o[0]||e.height!==o[1])&&([e.width,e.height]=o),D&&t/n<g*1.8)return M(),I();if(D)for(let e of[D.vel.now,D.vel.next,D.prs.now,D.prs.next,D.gap,D.ink.now,D.ink.next,D.dots.now,D.dots.next])h(e);g=t/n;let s=g>1.6;C=s?[g*.3,.52]:[g*.4,.8],w=s?[1,0]:[Math.cos(1),-Math.sin(1)];let[c,l]=[208,Math.min(860,Math.round(n*r*.7))],u=e=>[Math.round(e*g),e];D={vel:m(...u(c)),prs:m(...u(c)),gap:p(...u(c)),ink:m(...u(l)),dots:m(a,i,!0)},_=Math.random()*60,j(1/60,1),b=360,S=0,I()}).observe(e),N.addEventListener(`change`,I),e.addEventListener(`webglcontextlost`,()=>{D=P=null,e.hidden=!0}),{hurry:e=>void(v=e?2.4:1)}}var m=document.querySelector(`.gate-art canvas`),h=matchMedia(`(min-width: 64rem)`),g=null,_=()=>{if(m&&h.matches&&!g){try{g=p(m)}catch(e){console.error(e)}m.hidden=!g}};_(),h.addEventListener(`change`,_);var v=`<path d="M2 12s3.6-7 10-7 10 7 10 7-3.6 7-10 7S2 12 2 12Z"/><circle cx="12" cy="12" r="3"/>`;function y(e){let t=document.createElement(`button`),n=n=>{e.type=n?`text`:`password`,t.setAttribute(`aria-pressed`,String(n)),t.title=n?`隐藏密码`:`显示密码`,t.innerHTML=`<svg viewBox="0 0 24 24" aria-hidden="true">${v}${n?``:`<path d="M4 20 20 4"/>`}</svg>`};t.type=`button`,t.className=`peek`,t.setAttribute(`aria-label`,`显示密码`),t.setAttribute(`aria-controls`,e.id),t.onclick=()=>n(e.type===`password`),n(!1),e.after(t),e.form?.addEventListener(`submit`,()=>n(!1))}function b(e){let t=e.textContent;e.disabled=!0,e.innerHTML=`<svg viewBox="-32 -32 64 64" role="status" aria-label="正在提交"><path stroke-width="9" d="${n(0)}"/></svg>`;let i=e.querySelector(`path`);return matchMedia(`(prefers-reduced-motion: reduce)`).matches||requestAnimationFrame(function e(t){i.setAttribute(`d`,n(r(t))),i.isConnected&&requestAnimationFrame(e)}),()=>{e.disabled=!1,e.textContent=t}}async function x(e){let t=new DOMParser().parseFromString(await e.text(),`text/html`),n=t.querySelector(`main`);return!n||!t.body.classList.contains(`gate`)?!1:(document.querySelector(`main`).replaceWith(n),document.title=t.title,S(n),n.querySelector(`[autofocus]`)?.focus(),!0)}function S(e){e.querySelectorAll(`input[type=password]`).forEach(y);let t=e.querySelector(`form`);t?.addEventListener(`submit`,async n=>{n.preventDefault();let r=t.querySelector(`button:not([type])`);if(r.disabled)return;let i=new URLSearchParams([...new FormData(t)].map(([e,t])=>[e,String(t)])),a=b(r);g?.hurry(!0);try{let e=await fetch(t.action,{method:`POST`,body:i,redirect:`manual`});if(e.type===`opaqueredirect`)return location.assign(i.get(`next`)||`/`);await x(e)||t.submit()}catch{a();let n=e.querySelector(`.note`)??document.createElement(`p`);n.className=`note bad`,n.role=`alert`,n.textContent=`无法连接网关，请稍后重试。`,t.before(n)}g?.hurry(!1)});for(let t of e.querySelectorAll(`a[data-swap]`))t.addEventListener(`click`,async e=>{if(e.metaKey||e.ctrlKey||e.shiftKey||e.altKey)return;e.preventDefault();let n=await fetch(t.href).catch(()=>null);if(!n||n.redirected||!await x(n))return location.assign(t.href);history.pushState(null,``,t.href)})}S(document.querySelector(`main`)),addEventListener(`popstate`,()=>location.reload()),addEventListener(`pageshow`,e=>e.persisted&&location.reload());