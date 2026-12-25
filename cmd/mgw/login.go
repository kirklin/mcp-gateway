package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const loginWait = 5 * time.Minute

func (a *app) login(ctx context.Context, fs *flag.FlagSet, args []string) error {
	args, err := parse(fs, args, 1)
	if err != nil {
		return err
	}
	raw := a.env("MGW_URL")
	if old, _ := a.load(); raw == "" && old != nil {
		raw = old.URL
	}
	if len(args) > 0 {
		raw = args[0]
	}
	if raw == "" {
		return failf(codeUsage, "请填写网关地址，例如 mgw login https://mcp.example.com")
	}
	base, err := gatewayURL(raw)
	if err != nil {
		return failf(codeUsage, "%v", err)
	}
	if a.home == "" {
		return failf(codeUsage, "无法确定保存登录信息的目录，请设置 MGW_HOME")
	}
	if err := os.MkdirAll(a.home, 0o700); err != nil { // 先确认存得下，免得登录完了才发现
		return fmt.Errorf("无法写入 %s：%w", a.home, err)
	}
	l, err := a.authorize(ctx, base)
	if refused := (*refusal)(nil); errors.As(err, &refused) {
		return failf(codeLogin, "登录失败：%v", refused)
	} else if err != nil {
		return err
	}
	unlock, err := lock(ctx, filepath.Join(a.home, "lock"))
	if err != nil {
		return fmt.Errorf("无法写入 %s：%w", a.home, err)
	}
	defer unlock()
	old, _ := a.load()
	if err := a.save(l); err != nil {
		return fmt.Errorf("保存登录信息失败：%w", err)
	}
	if old != nil {
		a.revoke(ctx, old) // 旧的授权没用了。撤销不掉也不影响这次登录，到期会自动失效
	}
	fmt.Fprintf(a.out, "已登录 %s\n", base)
	if a.env("MGW_TOKEN") != "" {
		fmt.Fprintln(a.err, "已设置环境变量 MGW_TOKEN，将优先使用该令牌")
	}
	return nil
}

// authorize 走一遍授权码加 PKCE 的流程。
func (a *app) authorize(ctx context.Context, base string) (*login, error) {
	var res struct {
		Resource string
		Servers  []string `json:"authorization_servers"`
	}
	if err := a.fetch(ctx, base, base+"/.well-known/oauth-protected-resource/all/mcp", "", "", &res); err != nil {
		return nil, err
	}
	if res.Resource != base+"/all/mcp" { // 令牌只认网关自己的地址，用别名登录了也用不了
		if real, ok := strings.CutSuffix(res.Resource, "/all/mcp"); ok {
			return nil, failf(codeUsage, "该网关的地址为 %s，请使用该地址登录", real)
		}
		return nil, notGateway(base)
	}
	if len(res.Servers) == 0 {
		return nil, notGateway(base)
	}
	var meta struct {
		Issuer    string
		Authorize string `json:"authorization_endpoint"`
		Token     string `json:"token_endpoint"`
		Register  string `json:"registration_endpoint"`
		Revoke    string `json:"revocation_endpoint"`
	}
	issuer := strings.TrimSuffix(res.Servers[0], "/")
	if err := a.fetch(ctx, base, issuer+"/.well-known/oauth-authorization-server", "", "", &meta); err != nil {
		return nil, err
	}
	if strings.TrimSuffix(meta.Issuer, "/") != issuer || secure(meta.Authorize) != nil {
		return nil, notGateway(base)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("无法监听本机端口：%w", err)
	}
	defer listener.Close()
	callback := callbackOf(listener)
	wish, _ := json.Marshal(map[string]any{
		"client_name": "mgw 命令行", "redirect_uris": []string{callback}, "token_endpoint_auth_method": "none",
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
	})
	var client struct {
		ID string `json:"client_id"`
	}
	if err := a.fetch(ctx, base, meta.Register, "application/json", string(wish), &client); err != nil {
		return nil, err
	}

	verifier, state := rand.Text()+rand.Text(), rand.Text() // 规范要求 verifier 至少 43 个字符
	sum := sha256.Sum256([]byte(verifier))
	link := meta.Authorize + "?" + url.Values{
		"response_type": {"code"}, "client_id": {client.ID}, "redirect_uri": {callback}, "resource": {base + "/all/mcp"}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
	}.Encode()
	code, err := a.wait(ctx, listener, link, state, meta.Issuer)
	if err != nil {
		return nil, err
	}
	l := &login{URL: base, ClientID: client.ID, TokenURL: meta.Token, RevokeURL: meta.Revoke}
	return l, a.exchange(ctx, l, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {callback}, "code_verifier": {verifier}})
}

func callbackOf(l net.Listener) string { return "http://" + l.Addr().String() + "/callback" }

// wait 请用户在浏览器中登录，等授权码送回来。
func (a *app) wait(ctx context.Context, listener net.Listener, link, state, issuer string) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, loginWait, failf(codeLogin, "登录超时，请重新登录"))
	defer cancel()
	type answer struct {
		code string
		err  error
	}
	got := make(chan answer, 1)
	take := func(q url.Values) (string, bool) {
		if q.Get("state") != state { // 不是这次登录的回答
			return "登录已失效，请回到命令行重新登录。", false
		}
		ans, text := answer{code: q.Get("code")}, "已允许，请返回命令行。"
		if q.Get("error") != "" {
			ans.err = &refusal{q.Get("error"), q.Get("error_description")}
			if q.Get("error") == "access_denied" {
				ans.err = &refusal{Code: "请求已被拒绝"}
			}
			text = "登录失败：" + ans.err.Error() + "。"
		} else if ans.code == "" || q.Get("iss") != issuer {
			ans.err = &refusal{Code: "授权信息无效"}
			text = "登录失败：授权信息无效。"
		}
		select {
		case got <- ans:
		default:
		}
		return text, true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		text, _ := take(r.URL.Query())
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Referrer-Policy", "no-referrer") // 地址里有授权码
		fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><meta name="viewport" content="width=device-width"><meta name="color-scheme" content="light dark"><title>MCP 网关</title><body style="font:14px system-ui;text-align:center;padding-top:20vh">%s`, html.EscapeString(text))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(listener)
	defer func() { // 等页面发完再关
		limited, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		srv.Shutdown(limited)
	}()

	if a.browse(link) == nil {
		fmt.Fprintf(a.err, "请在浏览器中登录并允许。如未自动打开，请打开以下地址：\n%s\n", link)
	} else {
		fmt.Fprintf(a.err, "请在浏览器中打开以下地址，登录并允许：\n%s\n", link)
		if a.terminal { // 浏览器在另一台设备上，跳不回这里
			fmt.Fprintln(a.err, "如允许后页面无法打开，请将地址栏中的地址粘贴至此处：")
			go func() {
				for {
					line, err := a.readLine(ctx)
					if err != nil {
						return
					}
					if u, err := url.Parse(line); err == nil {
						if _, ok := take(u.Query()); ok {
							return
						}
					}
					fmt.Fprintf(a.err, "地址无效，请粘贴以 %s 开头的完整地址：\n", callbackOf(listener))
				}
			}()
		}
	}
	select {
	case ans := <-got:
		return ans.code, ans.err
	case <-ctx.Done():
		return "", context.Cause(ctx)
	}
}

// browse 打开浏览器。远程登录的机器上打开了用户也看不到，所以直接给地址。
func browse(link string) error {
	if own := os.Getenv("BROWSER"); own != "" {
		return start(own, link)
	}
	switch {
	case os.Getenv("SSH_CONNECTION") != "":
		return errors.New("没有浏览器")
	case runtime.GOOS == "darwin":
		return start("open", link)
	case runtime.GOOS == "windows":
		return start("rundll32", "url.dll,FileProtocolHandler", link)
	}
	return start("xdg-open", link)
}

// start 运行一个程序。有的程序打开网页后不会退出，所以只等一会儿，看它有没有马上出错。
func start(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		return nil
	}
}

func (a *app) logout(ctx context.Context, fs *flag.FlagSet, args []string) error {
	if _, err := parse(fs, args, 0); err != nil {
		return err
	}
	l, err := a.load()
	if l == nil && err == nil {
		fmt.Fprintln(a.out, "未登录")
		return nil
	}
	if l != nil {
		unlock, err := lock(ctx, filepath.Join(a.home, "lock")) // 别的进程正在续期的话，等它存好，不然它会把登录又存回来
		if err != nil {
			return fmt.Errorf("无法写入 %s：%w", a.home, err)
		}
		defer unlock()
		if latest, _ := a.load(); latest != nil {
			l = latest
		}
	}
	if err := os.Remove(a.file()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("无法删除 %s：%w", a.file(), err)
	}
	fmt.Fprintln(a.out, "已退出登录")
	if l != nil {
		if err := a.revoke(ctx, l); err != nil {
			fmt.Fprintf(a.err, "吊销令牌失败（%v），你可以在网关的「个人中心」中吊销\n", err)
		}
	}
	return nil
}

func (a *app) revoke(ctx context.Context, l *login) error {
	if l.RevokeURL == "" {
		return nil
	}
	var none map[string]any
	return a.fetch(ctx, l.URL, l.RevokeURL, "application/x-www-form-urlencoded", url.Values{"token": {l.Refresh}, "client_id": {l.ClientID}}.Encode(), &none)
}

func (a *app) status(ctx context.Context, fs *flag.FlagSet, args []string) error {
	if _, err := parse(fs, args, 0); err != nil {
		return err
	}
	acc, err := a.account()
	if err != nil {
		return err
	}
	fmt.Fprintf(a.out, "网关：%s\n", acc.url)
	me, err := acc.whoami(ctx)
	if err != nil {
		return err
	}
	c, err := a.connect(ctx, acc)
	if err != nil {
		return err
	}
	defer c.Close()
	groups, err := c.groups(ctx)
	if err != nil {
		return err
	}
	n := 0
	for _, g := range groups {
		n += g.Tools
	}
	how := "有效"
	if acc.token != "" { // 登录得到的会自动续期，令牌不会，要写明什么时候到期
		how = "有效期至" + me.Expires.Local().Format("2006年1月2日 15:04") + "（使用 MGW_TOKEN）"
	}
	fmt.Fprintf(a.out, "账号：%s\n登录：%s\n可用：%d个 MCP Server，%d个工具\n", me.User, how, len(groups), n)
	return nil
}
