package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp-gateway/store/storetest"
)

// startGateway 编译并启动一个真的网关，带着示例订单服务，数据库是临时的。
func startGateway(t *testing.T) (base, password string, stop func()) {
	dsn, dir := storetest.NewDSN(t), t.TempDir()
	bin := filepath.Join(dir, "gateway.exe")
	if out, err := exec.Command("go", "build", "-o", bin, "../gateway").CombinedOutput(); err != nil {
		t.Fatalf("网关编译不了：%s", out)
	}
	addr, demo := freeAddr(t), freeAddr(t)
	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "dev", "-addr", addr, "-demo", demo, "-dir", dir)
	cmd.Env = append(os.Environ(), "DATABASE_URL="+dsn)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceFunc(func() { cmd.Process.Kill(); cmd.Wait(); log.Close() })
	t.Cleanup(stop)
	_, port, _ := net.SplitHostPort(addr)
	base = "http://localhost:" + port
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if res, err := http.Get(base + "/login"); err == nil {
			res.Body.Close()
			break
		} else if time.Now().After(deadline) {
			raw, _ := os.ReadFile(log.Name())
			t.Fatalf("网关没有启动：%v\n%s", err, raw)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "admin-password"))
	if err != nil {
		t.Fatal(err)
	}
	return base, strings.TrimSpace(string(raw)), stop
}

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// visitor 代替用户在浏览器里操作。
type visitor struct {
	http.Client
	base string
}

func (v *visitor) open(method, link string, form url.Values) (*http.Response, string, error) {
	req, err := http.NewRequest(method, link, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	res, err := v.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return res, string(body), err
}

func newVisitor(t *testing.T, base, password string) *visitor {
	jar, _ := cookiejar.New(nil)
	v := &visitor{http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, base}
	if res, body, err := v.open("POST", base+"/login", url.Values{"name": {"admin"}, "password": {password}}); err != nil || res.StatusCode != 303 {
		t.Fatalf("登录不了：%v %s", err, body)
	}
	return v
}

// answer 在授权页面上点允许或拒绝，返回要跳回的地址。
func (v *visitor) answer(link, yes string) (string, error) {
	_, page, err := v.open("GET", link, nil)
	if err != nil {
		return "", err
	}
	sealed := regexp.MustCompile(`name="request" value="([^"]+)"`).FindStringSubmatch(page)
	if sealed == nil || !strings.Contains(page, "mgw 命令行") {
		return "", fmt.Errorf("不是授权页面：%s", page)
	}
	res, body, err := v.open("POST", v.base+"/oauth/authorize", url.Values{"request": {sealed[1]}, "answer": {yes}})
	if err != nil {
		return "", err
	}
	back, ok := strings.CutPrefix(res.Header.Get("Refresh"), "0;url=")
	if !ok {
		return "", fmt.Errorf("没有跳回：%s", body)
	}
	return back, nil
}

// browser 返回一个会点允许、再跳回命令行的浏览器。
func (v *visitor) browser(yes, want string) func(string) error {
	return func(link string) error {
		back, err := v.answer(link, yes)
		if err != nil {
			return err
		}
		if _, page, err := v.open("GET", back, nil); err != nil || !strings.Contains(page, want) {
			return fmt.Errorf("跳回的页面不对：%v %s", err, page)
		}
		return nil
	}
}

func TestEndToEnd(t *testing.T) {
	base, password, stop := startGateway(t)
	user := newVisitor(t, base, password)
	r := newRunner(t)
	file := filepath.Join(r.home, "login.json")

	r.want(codeUsage, []string{"请使用该地址登录", base}, "login", strings.Replace(base, "localhost", "127.0.0.1", 1))
	r.browse = user.browser("no", "请求已被拒绝")
	r.want(codeLogin, []string{"登录失败：请求已被拒绝"}, "login", base)
	if _, err := os.Stat(file); err == nil {
		t.Error("没有登录成功，不该存下什么")
	}
	r.browse = user.browser("yes", "已允许")
	r.want(0, []string{"已登录 " + base}, "login", base)
	first, _ := os.ReadFile(file)

	r.want(0, []string{"网关：" + base, "账号：admin", "登录：有效\n", "1个 MCP Server，3个工具"}, "status")
	r.want(0, []string{"orders  3个工具  金额单位为分"}, "list")
	r.want(0, []string{"金额单位为分", "orders/getOrder  ", "orders/refundOrder（写操作）"}, "list", "orders")
	r.want(codeFailed, []string{"MCP Server none 不存在"}, "list", "none")
	r.want(0, []string{"orders/refundOrder"}, "search", "退款")
	r.want(0, []string{"未找到工具"}, "search", "zzzz")
	r.want(0, []string{"body.amountCents：integer，必填", "MCP Server orders 的使用说明：\n金额单位为分"}, "show", "orders/refundOrder")
	r.want(0, []string{`status："paid" | "shipped" | "refunded"，选填`, "--fields"}, "show", "orders/searchOrders")
	r.want(codeFailed, []string{"工具 orders/none 不存在"}, "show", "orders/none")

	r.want(0, []string{"A1002", "机械键盘"}, "call", "orders/getOrder", "id=A1002")
	if out := r.want(0, []string{"129900"}, "call", "orders/getOrder", "id=A1002", "--fields", "id,amountCents"); strings.Contains(out, "张三") {
		t.Errorf("只要两个字段：%s", out)
	}
	r.want(0, []string{"A1004", "A1002"}, "call", "orders/searchOrders", "status=paid", "limit=5")
	r.want(codeFailed, []string{"参数错误"}, "call", "orders/searchOrders", "limit=500")
	r.want(codeUsage, []string{"请填写参数 body.amountCents"}, "call", "orders/refundOrder", "id=A1002")
	r.want(codeFailed, []string{"订单不存在"}, "call", "orders/getOrder", "id=B1")

	// 不是终端：给出网页，允许后用相同的参数再运行
	refund := []string{"call", "orders/refundOrder", "id=A1002", "body.amountCents=100", "body.reason=破损"}
	out := r.want(codeUser, []string{"操作未执行", base + "/confirm/"}, refund...)
	page := regexp.MustCompile(base + `/confirm/\S+`).FindString(out)
	r.want(codeUser, []string{page}, refund...)
	if _, body, err := user.open("GET", page, nil); err != nil || !strings.Contains(body, "破损") {
		t.Fatalf("确认页不对：%v %s", err, body)
	}
	user.open("POST", page, url.Values{"answer": {"yes"}})
	r.want(0, []string{`"refundedCents":100`}, refund...)
	r.want(codeUser, nil, refund...) // 允许一次只能执行一次

	// 终端：当场询问
	r.typed, r.in = true, "\n"
	r.want(codeFailed, []string{"允许执行", "破损", "操作未执行"}, refund...)
	r.in = "y\n"
	r.want(0, []string{`"refundedCents":200`}, refund...)
	r.typed, r.in = false, ""

	// 过期后几个进程同时续期，之后都还能用
	a := &app{home: r.home}
	l, err := a.load()
	if err != nil {
		t.Fatal(err)
	}
	l.Expires = time.Now()
	if err := a.save(l); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "call", "orders/getOrder", "id=A1001")
			cmd.Env = append(os.Environ(), "MGW_TEST_MAIN=1", "MGW_HOME="+r.home, "MGW_URL=", "MGW_TOKEN=")
			if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "手机壳") {
				t.Errorf("%v：%s", err, out)
			}
		})
	}
	wg.Wait()
	r.want(0, []string{"登录：有效"}, "status")
	if now, _ := a.load(); now.Refresh == l.Refresh {
		t.Error("没有续期")
	}

	// 再登录一次，旧的授权要撤销。这次浏览器在别的设备上，把地址粘贴回来
	before, _ := os.ReadFile(file)
	paste, typed := io.Pipe()
	r.typed = true
	r.browse = func(link string) error {
		back, err := user.answer(link, "yes")
		if err != nil {
			t.Error(err)
		}
		go io.WriteString(typed, "不对\n"+back+"\n")
		return errors.New("没有浏览器")
	}
	r.pipe = paste
	r.want(0, []string{"地址无效", "已登录"}, "login")
	r.pipe, r.typed = nil, false
	old := newRunner(t)
	os.WriteFile(filepath.Join(old.home, "login.json"), before, 0o600)
	old.want(codeLogin, []string{"登录已失效"}, "status")
	if string(first) == string(before) {
		t.Error("续期后应存下新的令牌")
	}

	current, _ := os.ReadFile(file)
	r.want(0, []string{"已退出登录"}, "logout")
	r.want(codeLogin, []string{"未登录"}, "list")
	os.WriteFile(filepath.Join(old.home, "login.json"), current, 0o600)
	old.want(codeLogin, []string{"登录已失效"}, "status")

	// 个人令牌
	req, _ := http.NewRequest("POST", base+"/api/tokens", strings.NewReader(`{"name":"测试","days":1}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	res, err := user.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	token := regexp.MustCompile(`"token":"([^"]+)"`).FindSubmatch(body)
	if token == nil {
		t.Fatalf("没有拿到令牌：%d", res.StatusCode)
	}
	r.env = map[string]string{"MGW_URL": base, "MGW_TOKEN": string(token[1])}
	r.want(0, []string{"账号：admin", "有效期至", "使用 MGW_TOKEN"}, "status")

	stop()
	r.want(codeGateway, []string{"无法连接 " + base, "连接被拒绝"}, "status")
}
