package web

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mcp-gateway/credential"
	"mcp-gateway/identity"
	"mcp-gateway/store"
)

// 这个文件是给人直接打开的网页，由服务器生成，没有脚本也能用。

func (c *console) render(w http.ResponseWriter, status int, page string, data any) {
	var b bytes.Buffer
	if err := c.pages.ExecuteTemplate(&b, page, data); err != nil {
		slog.Error("生成网页失败", "page", page, "err", err)
		http.Error(w, "网关内部错误，请稍后重试", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	b.WriteTo(w)
}

type message struct {
	Title, Text string
	Link, Label string
}

func (c *console) fail(w http.ResponseWriter, err error) {
	status, body := explain(err)
	c.render(w, status, "message.html", message{Title: "操作失败", Text: sentence(body["error"])})
}

// sentence 给报错补上句号。报错可能被拼进别的句子，所以本身末尾不带标点。
func sentence(text any) string {
	s := text.(string)
	if strings.HasSuffix(s, "。") {
		return s
	}
	return s + "。"
}

// jump 用一个中转页跳去别的网站。表单提交后直接跳走，会被浏览器的安全策略拦下。
func (c *console) jump(w http.ResponseWriter, target, text string) {
	w.Header().Set("Refresh", "0;url="+target)
	// 地址事先核对过，可能是 cursor:// 这样的应用链接，模板默认会把它当成危险内容去掉。
	c.render(w, 200, "jump.html", map[string]any{"Text": text, "URL": template.URL(target)})
}

// local 只接受自己站上的地址，防止有人用登录链接把用户带去假网站。
func local(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\\r\n\t") {
		return "/"
	}
	return next
}

// signedIn 返回登录的人。没登录就带他去登录，之后回到这一页。
func (c *console) signedIn(w http.ResponseWriter, r *http.Request) *identity.User {
	u, err := c.user(r)
	if err != nil {
		c.fail(w, err)
		return nil
	}
	if u == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
	}
	return u
}

func (c *console) loginPage(w http.ResponseWriter, r *http.Request) {
	next := local(r.URL.Query().Get("next"))
	if u, _ := c.user(r); u != nil {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	c.renderLogin(w, 200, next, "", "")
}

func (c *console) renderLogin(w http.ResponseWriter, status int, next, name, problem string) {
	c.render(w, status, "login.html", map[string]any{"Next": next, "Company": c.Identity.HasOIDC(), "SignUp": c.Identity.HasSignUp(), "Client": strings.HasPrefix(next, "/oauth/authorize"), "Name": name, "Error": problem})
}

func (c *console) login(w http.ResponseWriter, r *http.Request) {
	next := local(r.PostFormValue("next"))
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	name, password := r.PostFormValue("name"), r.PostFormValue("password")
	var u *identity.User
	var err error
	switch { // 必填项不交给浏览器查，它的提示跟着系统的语言走，不一定是中文
	case strings.TrimSpace(name) == "":
		err = store.Problemf(400, "请填写用户名")
	case password == "":
		err = store.Problemf(400, "请填写密码")
	default:
		u, err = c.Identity.Login(r.Context(), name, password, ip)
	}
	if err != nil {
		status, body := explain(err)
		c.renderLogin(w, status, next, name, sentence(body["error"]))
		return
	}
	c.enter(w, r, u, next)
}

func (c *console) signUpPage(w http.ResponseWriter, r *http.Request) {
	next := local(r.URL.Query().Get("next"))
	if u, _ := c.user(r); u != nil {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	if !c.Identity.HasSignUp() {
		c.fail(w, store.Problemf(404, "未开放注册，请联系管理员添加账号"))
		return
	}
	c.render(w, 200, "signup.html", map[string]any{"Next": next})
}

func (c *console) signUp(w http.ResponseWriter, r *http.Request) {
	next := local(r.PostFormValue("next"))
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	name, password, note := r.PostFormValue("name"), r.PostFormValue("password"), r.PostFormValue("note")
	var err error
	switch {
	case strings.TrimSpace(name) == "":
		err = store.Problemf(400, "请填写用户名")
	case password == "":
		err = store.Problemf(400, "请填写密码")
	default:
		err = c.Identity.SignUp(r.Context(), name, password, note, ip)
	}
	if err != nil {
		status, body := explain(err)
		c.render(w, status, "signup.html", map[string]any{"Next": next, "Name": name, "Note": note, "Error": sentence(body["error"])})
		return
	}
	c.render(w, 200, "signup.html", map[string]any{"Next": next, "Name": strings.ToLower(strings.TrimSpace(name)), "Done": true})
}

func (c *console) enter(w http.ResponseWriter, r *http.Request, u *identity.User, next string) {
	token, err := c.Identity.NewSession(r.Context(), u.ID)
	if err != nil {
		c.fail(w, err)
		return
	}
	c.setCookie(w, "session", token, identity.SessionTTL)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (c *console) companyLogin(w http.ResponseWriter, r *http.Request) {
	target, flow, err := c.Identity.StartLogin(r.Context(), local(r.URL.Query().Get("next")))
	if err == nil {
		err = c.keepFlow(w, "login", flow)
	}
	if err != nil {
		c.fail(w, err)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (c *console) loginCallback(w http.ResponseWriter, r *http.Request) {
	var flow identity.LoginFlow
	c.takeFlow(w, r, "login", &flow)
	u, err := c.Identity.FinishLogin(r.Context(), flow, r.URL.Query())
	if err != nil {
		c.fail(w, err)
		return
	}
	c.enter(w, r, u, local(flow.Next))
}

func (c *console) logout(w http.ResponseWriter, r *http.Request) {
	if err := c.Identity.EndSession(r.Context(), c.cookie(r, "session")); err != nil {
		slog.Warn("退出登录失败", "err", err)
	}
	c.setCookie(w, "session", "", -time.Second)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// authorizePage 问用户要不要让一个 MCP 客户端代表他。
func (c *console) authorizePage(w http.ResponseWriter, r *http.Request) {
	u := c.signedIn(w, r)
	if u == nil {
		return
	}
	a, back, err := c.Identity.ParseAuth(r.Context(), u, r.URL.Query())
	if err != nil {
		c.fail(w, err)
		return
	}
	if back != "" {
		c.jump(w, back, "请求无效，正在返回")
		return
	}
	sealed, err := c.DB.Seal("consent", a)
	if err != nil {
		c.fail(w, err)
		return
	}
	c.render(w, 200, "authorize.html", map[string]any{"User": u.Name, "Client": a.Name, "Registered": a.Registered, "ID": a.Client, "Server": a.Server(), "All": a.All(), "Target": a.Target(), "Site": a.Site(), "Request": base64.RawURLEncoding.EncodeToString(sealed)})
}

func (c *console) authorize(w http.ResponseWriter, r *http.Request) {
	u := c.signedIn(w, r)
	if u == nil {
		return
	}
	var a identity.AuthRequest
	raw, err := base64.RawURLEncoding.DecodeString(r.PostFormValue("request"))
	if err != nil || c.DB.Unseal("consent", raw, &a) != nil {
		c.fail(w, store.Problemf(400, "请求已失效，请在客户端中重新连接"))
		return
	}
	if r.PostFormValue("answer") != "yes" {
		c.jump(w, a.Refuse("access_denied", "用户已拒绝"), "已拒绝，正在返回「"+a.Name+"」")
		return
	}
	to, err := c.Identity.Grant(u, &a)
	if err != nil {
		c.fail(w, err)
		return
	}
	c.jump(w, to, "已允许，正在返回「"+a.Name+"」")
}

// connectPage 是 agent 给出的授权链接。先确认打开它的人就是发起调用的人。
func (c *console) connectPage(w http.ResponseWriter, r *http.Request) {
	u := c.signedIn(w, r)
	if u == nil {
		return
	}
	cred, err := c.Credentials.OpenTicket(r.PathValue("ticket"), u.ID)
	if err != nil {
		c.fail(w, err)
		return
	}
	c.render(w, 200, "connect.html", map[string]any{"User": u.Name, "Name": cred.Name, "Hosts": cred.Hosts, "ID": cred.ID})
}

func (c *console) connect(w http.ResponseWriter, r *http.Request) {
	u := c.signedIn(w, r)
	if u == nil {
		return
	}
	id, _ := strconv.ParseInt(r.PostFormValue("credential"), 10, 64)
	target, flow, err := c.Credentials.Start(u.ID, id)
	if err == nil {
		err = c.keepFlow(w, "connect", flow)
	}
	if err != nil {
		c.fail(w, err)
		return
	}
	c.jump(w, target, "正在前往授权页面")
}

func (c *console) connectCallback(w http.ResponseWriter, r *http.Request) {
	u := c.signedIn(w, r)
	if u == nil {
		return
	}
	var flow credential.Flow
	c.takeFlow(w, r, "connect", &flow)
	cred, err := c.Credentials.Finish(r.Context(), u.Name, u.ID, flow, r.URL.Query())
	if err != nil {
		c.fail(w, err)
		return
	}
	c.render(w, 200, "message.html", message{Title: fmt.Sprintf("已授权%q", cred.Name), Text: "你可以关闭此页面，返回客户端继续。", Link: "/console/mine", Label: "查看授权"})
}

// confirmPage 请用户本人确认一个操作。
func (c *console) confirmPage(w http.ResponseWriter, r *http.Request) {
	u := c.signedIn(w, r)
	if u == nil {
		return
	}
	q, err := c.Confirm.Get(r.Context(), r.PathValue("id"), u.ID)
	if err != nil {
		c.fail(w, err)
		return
	}
	c.render(w, 200, "confirm.html", map[string]any{"Q": q, "By": strings.Join(append(q.Via, q.Agent), " → "), "What": c.Gateway.Explain(q.Server, q.Tool, q.Args), "At": ago(time.Since(q.CreatedAt))})
}

// ago 说过了多久。不写钟点，因为服务器和用户多半不在同一个时区。
func ago(d time.Duration) string {
	if d < time.Minute {
		return "刚刚"
	}
	return fmt.Sprintf("%d分钟前", int(d.Minutes()))
}

func (c *console) decide(w http.ResponseWriter, r *http.Request) {
	u := c.signedIn(w, r)
	if u == nil {
		return
	}
	id, yes := r.PathValue("id"), r.PostFormValue("answer") == "yes"
	q, err := c.Confirm.Get(r.Context(), id, u.ID) // 先看一遍，点错链接的人能知道错在哪
	if err == nil {
		err = c.Confirm.Decide(r.Context(), id, u.ID, yes)
	}
	if err != nil {
		c.fail(w, err)
		return
	}
	if yes {
		c.render(w, 200, "message.html", message{Title: "已允许", Text: "请返回「" + q.Agent + "」继续。该操作需在5分钟内执行，且仅可执行一次。"})
		return
	}
	c.render(w, 200, "message.html", message{Title: "已拒绝", Text: "该操作不会执行。"})
}
