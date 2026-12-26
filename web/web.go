// Package web 是管理端：登录、授权和确认的网页，管理接口，以及控制台。
package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mcp-gateway/confirm"
	"mcp-gateway/control"
	"mcp-gateway/credential"
	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/store"
)

//go:embed pages/*.html
var pageFiles embed.FS

// 管理界面的源码在 web/console，这里只用编译好的文件。改了源码要重新编译，TestConsoleBuilt 会核对。
//
//go:embed all:console/dist/client
var consoleFiles embed.FS

const maxBody = 20 << 20 // 上传的接口定义最大。页面上限制为10MB，因为转成 JSON 后会变大

// Config 是管理端用到的各个部分。
type Config struct {
	BaseURL     string
	DB          *store.Store
	Identity    *identity.Service
	Credentials *credential.Service
	Confirm     *confirm.Service
	Control     *control.Service
	Gateway     *gateway.Gateway
	Protocols   []ProtocolInfo
	Finders     []FinderInfo
	IPHeader    string // 前面有反向代理时，从哪个请求头取用户的 IP
}

// ProtocolInfo 告诉界面怎么填一种服务。
type ProtocolInfo struct {
	ID       string       `json:"id"`
	Title    string       `json:"title"`
	URLHint  string       `json:"urlHint"`
	Document string       `json:"document"` // 能不能直接给接口定义，以及给什么。空表示不能
	Binary   bool         `json:"binary"`   // 接口定义不是文字，只能上传，不能粘贴
	Options  []OptionInfo `json:"options"`
}

// FinderInfo 是服务发现的一种来源，以及界面上怎么让人填。
type FinderInfo struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Hint       string `json:"hint"`
	URLHint    string `json:"urlHint"`    // 要填地址的话，给个例子。空表示不用填
	Namespaces bool   `json:"namespaces"` // 可以限定命名空间
}

// OptionInfo 是一个可以填的选项。
type OptionInfo struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	Hint  string `json:"hint"`
	Bool  bool   `json:"bool"`
}

type console struct {
	Config
	secure bool
	pages  *template.Template
	shell  asset // 管理界面的外壳，哪一页都是它，内容由脚本去取
	policy string
	assets map[string]asset
}

type asset struct {
	body, zipped []byte
	kind         string
}

const (
	consoleBase = "/console/"
	policy      = "default-src 'none'; script-src 'self'%s; style-src 'self'; img-src 'self' data:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
)

// New 返回管理端的入口。数据面的请求不走这里。
func New(cfg Config) (http.Handler, error) {
	c := &console{Config: cfg, secure: strings.HasPrefix(cfg.BaseURL, "https://"), assets: map[string]asset{}}
	if err := c.loadConsole(); err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.Handle("GET /{$}", http.RedirectHandler(consoleBase, http.StatusFound))
	mux.HandleFunc("GET /console", c.page)
	mux.HandleFunc("GET /console/{path...}", c.page)
	mux.HandleFunc("GET /console/assets/{name...}", c.asset)

	mux.HandleFunc("GET /login", c.loginPage)
	mux.HandleFunc("POST /login", c.login)
	mux.HandleFunc("GET /login/signup", c.signUpPage)
	mux.HandleFunc("POST /login/signup", c.signUp)
	mux.HandleFunc("GET /login/company", c.companyLogin)
	mux.HandleFunc("GET /login/callback", c.loginCallback)
	mux.HandleFunc("POST /logout", c.logout)
	mux.HandleFunc("GET /oauth/authorize", c.authorizePage)
	mux.HandleFunc("POST /oauth/authorize", c.authorize)
	mux.HandleFunc("GET /connect/{ticket}", c.connectPage)
	mux.HandleFunc("POST /connect", c.connect)
	mux.HandleFunc("GET /connect/callback", c.connectCallback)
	mux.HandleFunc("GET /confirm/{id}", c.confirmPage)
	mux.HandleFunc("POST /confirm/{id}", c.decide)

	mux.HandleFunc("GET /.well-known/oauth-authorization-server", c.Identity.AuthServerMetadata)
	mux.HandleFunc("POST /oauth/register", c.Identity.Register)
	mux.HandleFunc("POST /oauth/token", c.Identity.Token)
	mux.HandleFunc("POST /oauth/revoke", c.Identity.Revoke)
	mux.HandleFunc("GET /oauth/userinfo", c.Identity.UserInfo)
	mux.HandleFunc("GET /oauth/client.json", c.Credentials.ClientMetadata)
	mux.HandleFunc("GET /.well-known/jwks.json", c.Credentials.JWKS)
	c.api(mux)

	return c.clientIP(c.headers(http.NewCrossOriginProtection().Handler(http.MaxBytesHandler(mux, maxBody)))), nil
}

// loadConsole 读出编译好的界面。文件名里带着内容的摘要，服务器生成的网页要用哪份样式和图标，从外壳里找。
func (c *console) loadConsole() error {
	const root = "console/dist/client"
	err := fs.WalkDir(consoleFiles, root, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := consoleFiles.ReadFile(name)
		if err != nil {
			return err
		}
		kind := mime.TypeByExtension(path.Ext(name))
		if path.Ext(name) == ".js" { // 有的系统会认成别的类型，浏览器就不肯执行
			kind = "text/javascript; charset=utf-8"
		}
		var zipped bytes.Buffer
		z := gzip.NewWriter(&zipped)
		z.Write(body)
		z.Close()
		c.assets[strings.TrimPrefix(name, root+"/")] = asset{body, zipped.Bytes(), kind}
		return nil
	})
	if err != nil {
		return err
	}
	shell, ok := c.assets["_shell.html"]
	style, icon := string(styleLink.Find(shell.body)), string(iconLink.Find(shell.body))
	_, styled := c.assets[strings.TrimPrefix(style, consoleBase)]
	_, marked := c.assets[strings.TrimPrefix(icon, consoleBase)]
	if !ok || !styled || !marked {
		return errors.New("控制台未构建，请在 web/console 中运行 pnpm build")
	}
	c.shell = shell
	// 外壳里有几小段脚本，是框架编译时写进去的。只放行这几段，别的写在网页里的脚本仍然不能执行。
	allowed := ""
	for _, m := range inlineScript.FindAllSubmatch(shell.body, -1) {
		if !bytes.Contains(m[1], []byte("src=")) {
			sum := sha256.Sum256(m[2])
			allowed += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		}
	}
	c.policy = fmt.Sprintf(policy, allowed)
	links := map[string]string{"Style": style, "Icon": icon}
	for name := range c.assets { // 登录页右边那幅图的脚本，单独编译，外壳里没有
		if strings.HasPrefix(name, "assets/gate-") {
			links["Gate"] = consoleBase + name
		}
	}
	if links["Gate"] == "" {
		return errors.New("控制台未构建，请在 web/console 中运行 pnpm build")
	}
	c.pages, err = template.New("").Funcs(template.FuncMap{"assets": func() map[string]string { return links }}).ParseFS(pageFiles, "pages/*.html")
	return err
}

var (
	styleLink    = regexp.MustCompile(consoleBase + `assets/styles-[\w-]+\.css`)
	iconLink     = regexp.MustCompile(consoleBase + `assets/icon-[\w-]+\.svg`)
	inlineScript = regexp.MustCompile(`(?s)<script([^>]*)>(.*?)</script>`)
)

// page 给出管理界面。没登录就先去登录，之后回到这一页。
func (c *console) page(w http.ResponseWriter, r *http.Request) {
	if c.signedIn(w, r) == nil {
		return
	}
	w.Header().Set("Content-Security-Policy", c.policy)
	c.shell.serve(w, r)
}

// asset 给出界面的脚本、样式和图标。登录页也要用，所以不用登录。
func (c *console) asset(w http.ResponseWriter, r *http.Request) {
	a, ok := c.assets["assets/"+r.PathValue("name")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // 内容变了，文件名就变，所以可以一直留着
	a.serve(w, r)
}

func (a asset) serve(w http.ResponseWriter, r *http.Request) {
	h, body := w.Header(), a.body
	h.Set("Content-Type", a.kind)
	h.Set("Vary", "Accept-Encoding")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		body = a.zipped
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.Write(body)
}

// clientIP 把连接的地址换成用户自己的地址，后面按 IP 限流才分得开。前面没有反向代理就不用换。
func (c *console) clientIP(next http.Handler) http.Handler {
	if c.IPHeader == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 最后一个是自己的反向代理加的，前面的都可能是伪造的。有的代理会另起一行，有的会带上端口。
		all := strings.Split(strings.Join(r.Header.Values(c.IPHeader), ","), ",")
		last := strings.TrimSpace(all[len(all)-1])
		if host, _, err := net.SplitHostPort(last); err == nil {
			last = host
		}
		if net.ParseIP(last) != nil {
			r = r.WithContext(r.Context()) // 复制一份再改
			r.RemoteAddr = net.JoinHostPort(last, "0")
		}
		next.ServeHTTP(w, r)
	})
}

// headers 是全站的安全响应头。页面只用自己站上的脚本和样式，也不许被别的网站嵌进去。
func (c *console) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", fmt.Sprintf(policy, ""))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if c.secure {
			h.Set("Strict-Transport-Security", "max-age=31536000") // 让浏览器以后只走 https
		}
		next.ServeHTTP(w, r)
	})
}

// cookie 的名字。用 https 时加上 __Host- 前缀，浏览器会保证它不是别的子域名塞进来的。
func (c *console) cookieName(name string) string {
	if c.secure {
		return "__Host-mcp_" + name
	}
	return "mcp_" + name
}

func (c *console) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: c.cookieName(name), Value: value, Path: "/", MaxAge: int(ttl.Seconds()), HttpOnly: true, Secure: c.secure, SameSite: http.SameSiteLaxMode})
}

func (c *console) cookie(r *http.Request, name string) string {
	if v, err := r.Cookie(c.cookieName(name)); err == nil {
		return v.Value
	}
	return ""
}

// 做到一半的流程加密后放在浏览器里，服务器不用记，几个副本之间也不用同步。
func (c *console) keepFlow(w http.ResponseWriter, name string, v any) error {
	sealed, err := c.DB.Seal("cookie "+name, v)
	if err == nil {
		c.setCookie(w, name, base64.RawURLEncoding.EncodeToString(sealed), 10*time.Minute)
	}
	return err
}

func (c *console) takeFlow(w http.ResponseWriter, r *http.Request, name string, v any) {
	if raw, err := base64.RawURLEncoding.DecodeString(c.cookie(r, name)); err == nil {
		c.DB.Unseal("cookie "+name, raw, v)
	}
	c.setCookie(w, name, "", -time.Second)
}

func (c *console) user(r *http.Request) (*identity.User, error) {
	return c.Identity.Session(r.Context(), c.cookie(r, "session"))
}

// api 把一个处理函数变成接口：查登录和角色，解析 JSON，统一回错。
func api[In any](c *console, role string, f func(ctx context.Context, u *identity.User, r *http.Request, in In) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := func() (any, error) {
			u, err := c.user(r)
			if err != nil {
				return nil, err
			}
			if u == nil {
				return nil, store.Problemf(401, "请先登录")
			}
			if ok, err := c.allowed(r.Context(), u, role); err != nil {
				return nil, err
			} else if !ok {
				return nil, store.Problemf(403, "无权执行该操作")
			}
			var in In
			if r.Method == http.MethodPost || r.Method == http.MethodPut {
				if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
					return nil, store.Problemf(415, "请求格式错误，仅支持 JSON")
				}
				err := json.NewDecoder(r.Body).Decode(&in)
				if errors.As(err, new(*http.MaxBytesError)) {
					return nil, store.Problemf(413, "内容不能超过%dMB", maxBody>>20)
				} else if err != nil && !errors.Is(err, io.EOF) { // 什么都没写，就当作各项都没填
					return nil, store.Problemf(400, "请求体无效：%v", err)
				}
			}
			return f(r.Context(), u, r, in)
		}()
		if err != nil {
			status, body := explain(err)
			writeJSON(w, status, body)
			return
		}
		if out == nil {
			out = struct{}{}
		}
		writeJSON(w, 200, out)
	}
}

const (
	everyone = ""
	viewer   = identity.Viewer
	admin    = identity.Admin
)

func (c *console) allowed(ctx context.Context, u *identity.User, role string) (bool, error) {
	switch role {
	case everyone:
		return true, nil
	case viewer:
		if u.Is(identity.Viewer, identity.Editor) {
			return true, nil
		}
		return c.Control.IsOwner(ctx, u)
	}
	return u.Is(role), nil
}

// explain 把错误变成给用户看的样子。没料到的错误只进日志，不给细节。
func explain(err error) (int, map[string]any) {
	var p *store.Problem
	switch {
	case errors.As(err, &p):
		return p.Status, map[string]any{"error": p.Text, "data": p.Data}
	case errors.Is(err, context.Canceled):
		return 499, map[string]any{"error": "已取消"}
	}
	slog.Error("控制面出错", "err", err)
	return 500, map[string]any{"error": "网关内部错误，请稍后重试。详细信息可查看网关日志"}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
