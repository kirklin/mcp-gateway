package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// login 是保存在本机的登录信息。
type login struct {
	URL       string    `json:"url"`
	ClientID  string    `json:"clientId"`
	TokenURL  string    `json:"tokenUrl"`
	RevokeURL string    `json:"revokeUrl"`
	Access    string    `json:"accessToken"`
	Refresh   string    `json:"refreshToken"`
	Expires   time.Time `json:"expires"` // 访问令牌的有效期
}

func (a *app) file() string { return filepath.Join(a.home, "login.json") }

// load 读取登录信息。没有登录时返回空。
func (a *app) load() (*login, error) {
	if a.home == "" { // 容器里可能没有用户目录，这时只能用环境变量
		return nil, nil
	}
	raw, err := os.ReadFile(a.file())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var l login
	if err == nil {
		err = json.Unmarshal(raw, &l)
	}
	if err != nil {
		return nil, failf(codeLogin, "无法读取登录信息 %s，请重新登录", a.file())
	}
	return &l, nil
}

// save 先写到旁边再改名，别的进程不会读到一半的内容。
func (a *app) save(l *login) error {
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(a.home, "login-*") // 权限是 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), a.file())
}

// account 是这次要用的网关和令牌。
type account struct {
	app   *app
	url   string
	token string // 来自环境变量
	saved *login

	mu     sync.Mutex
	failed error // 已经用不了了，后面的请求不用重试
}

func (a *app) account() (*account, error) {
	saved, err := a.load()
	token := a.env("MGW_TOKEN")
	if err != nil && token == "" {
		return nil, err
	}
	acc := &account{app: a, token: token}
	if raw := a.env("MGW_URL"); raw != "" {
		if acc.url, err = gatewayURL(raw); err != nil {
			return nil, failf(codeUsage, "MGW_URL：%v", err)
		}
	} else if saved != nil {
		acc.url = saved.URL
	}
	switch {
	case acc.url == "" && token != "":
		return nil, failf(codeLogin, "未设置 MGW_URL")
	case token != "":
	case saved != nil && saved.URL == acc.url:
		acc.saved = saved
	case acc.url != "":
		return nil, failf(codeLogin, "未登录 %s，请运行 mgw login %s", acc.url, acc.url)
	default:
		return nil, failf(codeLogin, "未登录，请运行 mgw login <网关地址>")
	}
	return acc, nil
}

// gatewayURL 整理用户填的地址，只留下协议和域名。
func gatewayURL(raw string) (string, error) {
	if raw = strings.TrimSpace(raw); !strings.Contains(raw, "://") {
		if host, _, _ := strings.Cut(raw, "/"); isLoopback(host) {
			raw = "http://" + raw
		} else {
			raw = "https://" + raw
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("地址格式错误，例如 https://mcp.example.com")
	}
	base := strings.ToLower(u.Scheme + "://" + u.Host)
	return base, secure(base)
}

// secure 只允许 https 和本机地址，否则令牌会明文传输。
func secure(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Host)) {
		return errors.New("地址需使用 https，或指向本机")
	}
	return nil
}

func isLoopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// newClient 不跟随跳转：网关不会让人跳走，跟过去可能把令牌带给别人。
func newClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// RoundTrip 给请求带上令牌。令牌失效时续期，重试一次。
func (c *account) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		r.Body.Close() // 真正发出去的是下面的副本
	}
	c.mu.Lock()
	err := c.failed
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	token, err := c.current(r.Context(), "")
	var res *http.Response
	for try := 0; err == nil && try < 2; try++ {
		if res, err = c.send(r, token); err != nil || res.StatusCode != http.StatusUnauthorized {
			break
		}
		res.Body.Close()
		if try == 1 {
			err = c.expired()
		} else {
			token, err = c.current(r.Context(), token)
		}
	}
	if err == nil {
		err = unusable(c.url, res)
	}
	if err != nil && r.Context().Err() == nil {
		c.mu.Lock()
		c.failed = err
		c.mu.Unlock()
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

// who 是令牌的主人。
type who struct {
	User    string    `json:"sub"`
	Expires time.Time `json:"expires_at"`
}

func (c *account) whoami(ctx context.Context) (*who, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"/oauth/userinfo", nil)
	if err != nil {
		return nil, err
	}
	res, err := c.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	me := new(who)
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(me) != nil || me.User == "" {
		return nil, notGateway(c.url)
	}
	return me, nil
}

func (c *account) send(r *http.Request, token string) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	if r.GetBody != nil {
		var err error
		if r2.Body, err = r.GetBody(); err != nil {
			return nil, err
		}
	}
	r2.Header.Set("Authorization", "Bearer "+token)
	res, err := c.app.http.Transport.RoundTrip(r2)
	if err != nil {
		return nil, offline(c.url, err)
	}
	return res, nil
}

func (c *account) expired() error {
	if c.token != "" {
		return failf(codeLogin, "MGW_TOKEN 无效、已过期或已吊销，请更换")
	}
	return failf(codeLogin, "登录已失效，请运行 mgw login %s", c.url)
}

// current 返回能用的访问令牌。rejected 是刚被网关拒绝的那个，不能再用。
//
// 续期后，旧的续期令牌就作废了，再用一次会让整个授权失效。所以同一时间只让一个进程续期，
// 其他进程等它做完，直接用它存下的。
func (c *account) current(ctx context.Context, rejected string) (string, error) {
	if c.token != "" {
		if rejected != "" {
			return "", c.expired()
		}
		return c.token, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	good := func(l *login) bool { return l.Access != rejected && time.Until(l.Expires) > time.Minute }
	if good(c.saved) {
		return c.saved.Access, nil
	}
	unlock, err := lock(ctx, filepath.Join(c.app.home, "lock"))
	if ctx.Err() != nil {
		return "", ctx.Err()
	} else if err != nil { // 存不下新的就不能续期，不然下次只能重新登录
		return "", failf(codeLogin, "登录需续期，但无法写入 %s，请在终端中运行 mgw status 后重试", c.app.home)
	}
	defer unlock()
	latest, err := c.app.load()
	if err != nil {
		return "", err
	}
	if latest == nil || latest.URL != c.url { // 等锁的时候，用户退出了登录，或登录了别的网关
		return "", c.expired()
	}
	if c.saved = latest; good(latest) {
		return latest.Access, nil
	}
	next := *latest
	if err := c.app.exchange(ctx, &next, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {latest.Refresh}}); err != nil {
		if refused := (*refusal)(nil); errors.As(err, &refused) {
			return "", c.expired()
		}
		return "", err
	}
	if err := c.app.save(&next); err != nil {
		return "", fmt.Errorf("保存登录信息失败：%w", err)
	}
	c.saved = &next
	return next.Access, nil
}

// refusal 是授权服务器的拒绝。
type refusal struct {
	Code string `json:"error"`
	Desc string `json:"error_description"`
}

func (r *refusal) Error() string {
	if r.Desc != "" {
		return r.Desc
	}
	return r.Code
}

// exchange 换取令牌，写进 l。
func (a *app) exchange(ctx context.Context, l *login, form url.Values) error {
	form.Set("client_id", l.ClientID)
	form.Set("resource", l.URL+"/all/mcp")
	var out struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Seconds int    `json:"expires_in"`
	}
	if err := a.fetch(ctx, l.URL, l.TokenURL, "application/x-www-form-urlencoded", form.Encode(), &out); err != nil {
		return err
	}
	if out.Access == "" {
		return failf(codeGateway, "%s 未返回令牌", l.URL)
	}
	if out.Refresh != "" {
		l.Refresh = out.Refresh
	}
	l.Access, l.Expires = out.Access, time.Now().Add(time.Duration(out.Seconds)*time.Second)
	return nil
}

// fetch 请求登录用的接口。body 为空时使用 GET。
func (a *app) fetch(ctx context.Context, base, link, kind, body string, out any) error {
	if err := secure(link); err != nil {
		return failf(codeGateway, "%s 返回的地址不安全，已停止登录：%s", base, link)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, link, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != "" {
		req.Header.Set("Content-Type", kind)
	}
	res, err := a.http.Do(req)
	if err != nil {
		return offline(base, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return offline(base, err)
	}
	if res.StatusCode >= 400 && res.StatusCode < 500 {
		if no := new(refusal); json.Unmarshal(raw, no) == nil && no.Code != "" {
			return no
		}
	}
	if err := unusable(base, res); err != nil {
		return err
	}
	if res.StatusCode >= 300 || json.Unmarshal(raw, out) != nil {
		return notGateway(base)
	}
	return nil
}

func notGateway(base string) error {
	return failf(codeGateway, "%s 不是 MCP 网关，请检查地址", base)
}

// unusable 说明网关为什么没有正常回答。能交给上层处理的返回空。
func unusable(base string, res *http.Response) (err error) {
	json := strings.HasPrefix(res.Header.Get("Content-Type"), "application/json")
	switch {
	case res.StatusCode >= 500:
		err = failf(codeGateway, "网关暂不可用（HTTP %d），请稍后重试", res.StatusCode)
	case res.StatusCode >= 300 && res.StatusCode < 400, res.StatusCode == 404 && !json:
		err = notGateway(base)
	default:
		return nil
	}
	res.Body.Close()
	return err
}

// offline 说明为什么连不上。
func offline(base string, err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	why := err.Error()
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var slow net.Error
	switch {
	case errors.As(err, &dns) && dns.IsNotFound:
		why = "域名解析失败，请检查地址"
	case errors.Is(err, syscall.ECONNREFUSED):
		why = "连接被拒绝，请检查地址和网关状态"
	case errors.As(err, &cert):
		why = "TLS 证书无效，请联系管理员"
	case errors.As(err, &slow) && slow.Timeout():
		why = "连接超时，请检查网络"
	}
	return failf(codeGateway, "无法连接 %s：%s", base, why)
}
