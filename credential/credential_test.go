package credential

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"mcp-gateway/gateway"
	"mcp-gateway/internal/fakeidp"
	"mcp-gateway/store"
	"mcp-gateway/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

const base = "https://mcp.example.com"

type env struct {
	*Service
	t     *testing.T
	alice gateway.Caller
}

func setup(t *testing.T) *env {
	t.Parallel()
	db := storetest.New(t)
	id, err := store.Value[int64](t.Context(), db, `insert into users (name) values ('alice') returning id`)
	if err != nil {
		t.Fatal(err)
	}
	return &env{New(db, base, http.DefaultClient, http.DefaultClient), t, gateway.Caller{ID: id, User: "alice", Agent: "bot"}}
}

func (e *env) reload() {
	e.t.Helper()
	c, err := e.Load(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	raw, _ := json.Marshal(c) // 走一遍磁盘快照的格式
	if strings.Contains(string(raw), "SECRET") {
		e.t.Error("快照里不能有明文密钥")
	}
	c = Config{}
	if err := json.Unmarshal(raw, &c); err != nil {
		e.t.Fatal(err)
	}
	if err := e.Use(c); err != nil {
		e.t.Fatal(err)
	}
}

// add 存一份凭证，再建一个用它的服务，返回服务里的一个工具。
func (e *env) add(c Credential, secret string) gateway.Tool {
	e.t.Helper()
	if c.Hosts == nil {
		c.Hosts = []string{"api.example.com"}
	}
	c.Name = "c" + strconv.Itoa(int(time.Now().UnixNano()))
	id, err := e.Save(e.t.Context(), "root", c, secret)
	if err != nil {
		e.t.Fatal(err)
	}
	src, err := store.Value[int64](e.t.Context(), e.db, `insert into sources (name, protocol, credential_id, created_by) values ($1, 'http', $2, 'root') returning id`, c.Name, id)
	if err != nil {
		e.t.Fatal(err)
	}
	e.reload()
	return gateway.Tool{Name: "x", Host: "api.example.com", Source: strconv.FormatInt(src, 10)}
}

func (e *env) get(t gateway.Tool) (gateway.Credential, error) {
	return e.Credentials(e.t.Context(), e.alice, "orders", t)
}

func status(err error) int {
	var p *store.Problem
	if errors.As(err, &p) {
		return p.Status
	}
	return 0
}

func TestStatic(t *testing.T) {
	e := setup(t)
	if c, err := e.get(gateway.Tool{Source: "99"}); err != nil || c.Header != nil {
		t.Errorf("没配凭证的来源，什么都不带：%+v %v", c, err)
	}
	h := e.add(Credential{Kind: Header, Settings: Settings{Name: "x-api-key", Prefix: "k "}}, "SECRET")
	c, err := e.get(h)
	if err != nil || c.Header.Get("X-Api-Key") != "k SECRET" {
		t.Errorf("%+v %v", c, err)
	}
	if e.Rejected(t.Context(), e.alice, h, c) {
		t.Error("固定的密钥，再取还是同一个，不用重试")
	}
	h.Host = "evil.example.com"
	if _, err := e.get(h); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("来源被改去了别的主机，凭证不能跟着发过去：%v", err)
	}
	q := e.add(Credential{Kind: Query, Settings: Settings{Name: "appid"}}, "SECRET")
	if c, err := e.get(q); err != nil || c.Query.Get("appid") != "SECRET" || c.Header != nil {
		t.Errorf("%+v %v", c, err)
	}
}

// TestHostRange 核对凭证的发送范围，包括想绕过它的写法。
func TestHostRange(t *testing.T) {
	hosts := []string{"api.example.com", "*.shop.svc:*", "*.corp.com", "db.internal:*"}
	for host, want := range map[string]bool{
		"api.example.com": true, "API.example.com": true, "api.example.com:8443": false, "x.api.example.com": false,
		"orders.shop.svc": true, "orders.shop.svc:8080": true, "a.b.shop.svc:1": true, "shop.svc": false, ".shop.svc": false, "evilshop.svc": false, "orders.shop.svc.evil.com": false,
		"a.corp.com": true, "a.corp.com:8080": false, "corp.com": false, "db.internal:5432": true, "db.internal": true,
		"dns://8.8.8.8/orders.shop.svc:9090": false, "dns:///orders.shop.svc:9090": false, "unix:/x.shop.svc": false, "evil.com/.shop.svc:80": false, "evil.com#.corp.com": false, "": false,
	} {
		if got := covers(hosts, host); got != want {
			t.Errorf("%q：得到 %v，应为 %v", host, got, want)
		}
	}
	for h, want := range map[string]bool{"api.example.com": true, "*.example.com": true, "*.svc:*": true, "a:8080": true, "[::1]:80": true, "*": false, "*.": false, "*:*": false, "a.*.com": false, "*a.com": false, "*.*.com": false, "a:8*": false, "*..com": false} {
		if got := okHost(h); got != want {
			t.Errorf("%q 能不能用：得到 %v，应为 %v", h, got, want)
		}
	}
	e := setup(t)
	if err := e.RotateKey(t.Context(), "系统", true); err != nil {
		t.Fatal(err)
	}
	tool := e.add(Credential{Kind: JWT, Hosts: []string{"*.shop.svc:*"}, Settings: Settings{Audience: "svc:{host}"}}, "")
	for _, name := range []string{"orders.shop.svc", "stock.shop.svc"} { // 每个服务拿到的令牌只写给它自己
		tool.Host = name + ":8080"
		c, err := e.get(tool)
		if err != nil {
			t.Fatal(err)
		}
		tok, err := jwt.ParseSigned(strings.TrimPrefix(c.Header.Get("Authorization"), "Bearer "), []jose.SignatureAlgorithm{jose.ES256})
		var std jwt.Claims
		if err != nil || tok.UnsafeClaimsWithoutVerification(&std) != nil || !slices.Equal(std.Audience, jwt.Audience{"svc:" + name}) {
			t.Errorf("%s：%+v %v", name, std, err)
		}
	}
	tool.Host = "evil.example.com"
	if _, err := e.get(tool); err == nil {
		t.Error("不在范围内的主机，不能给")
	}
	wide := Credential{Name: "wide", Kind: Header, Hosts: []string{"*.example.com"}, Settings: Settings{Name: "Authorization"}}
	id, err := e.Save(t.Context(), "root", wide, "SECRET")
	if err != nil {
		t.Fatal(err)
	}
	wide.ID, wide.Hosts = id, []string{"a.example.com"}
	if _, err := e.Save(t.Context(), "root", wide, ""); err != nil {
		t.Errorf("范围缩小，不用重填密钥：%v", err)
	}
	wide.Hosts = []string{"*.example.com"}
	if _, err := e.Save(t.Context(), "root", wide, ""); status(err) != 400 {
		t.Errorf("范围扩大，要重填密钥：%v", err)
	}
}

func TestSaveRules(t *testing.T) {
	e := setup(t)
	ctx := t.Context()
	ok := Credential{Name: "a", Kind: Header, Hosts: []string{"https://API.example.com/v1"}, Settings: Settings{Name: "Authorization"}}
	id, err := e.Save(ctx, "root", ok, "SECRET")
	if err != nil {
		t.Fatal(err)
	}
	list, err := e.List(ctx)
	if err != nil || len(list) != 1 || !slices.Equal(list[0].Hosts, []string{"api.example.com"}) || !list[0].HasSecret {
		t.Fatalf("粘贴整个网址，也要能认出主机：%+v %v", list, err)
	}
	change := func(f func(*Credential)) Credential {
		c := Credential{Name: "b", Kind: Header, Hosts: []string{"api.example.com"}, Settings: Settings{Name: "Authorization"}}
		f(&c)
		return c
	}
	oauth := Settings{ClientID: "x", TokenURL: "https://a.example.com/t", AuthorizeURL: "https://a.example.com/a"}
	for name, c := range map[string]struct {
		c      Credential
		secret string
	}{
		"没有主机":     {change(func(c *Credential) { c.Hosts = nil }), "s"},
		"没有密钥":     {change(func(c *Credential) {}), ""},
		"密钥有换行":    {change(func(c *Credential) {}), "a\nB: c"},
		"请求头不对":    {change(func(c *Credential) { c.Settings.Name = "a b" }), "s"},
		"不能是 Host": {change(func(c *Credential) { c.Settings.Name = "host" }), "s"},
		"不认识的种类":   {change(func(c *Credential) { c.Kind = "x" }), "s"},
		"没写给谁的":    {change(func(c *Credential) { c.Kind, c.Settings = JWT, Settings{} }), ""},
		"明文地址": {change(func(c *Credential) {
			c.Kind, c.Settings = Client, Settings{ClientID: "x", TokenURL: "http://a.example.com/t"}
		}), "s"},
		"没有授权页": {change(func(c *Credential) {
			c.Kind, c.Settings = User, Settings{ClientID: "x", TokenURL: "https://a.example.com/t"}
		}), "s"},
	} {
		if _, err := e.Save(ctx, "root", c.c, c.secret); status(err) != 400 {
			t.Errorf("%s：应该拒绝，得到 %v", name, err)
		}
	}
	if _, err := e.Save(ctx, "root", change(func(c *Credential) { c.Name = "a" }), "s"); status(err) != 409 {
		t.Errorf("重名：%v", err)
	}
	edit := change(func(c *Credential) { c.ID, c.Name = id, "a2" })
	if _, err := e.Save(ctx, "root", edit, ""); err != nil {
		t.Errorf("只改名字不用重填密钥：%v", err)
	}
	edit.Hosts = []string{"api.example.com", "evil.example.com"}
	if _, err := e.Save(ctx, "root", edit, ""); status(err) != 400 {
		t.Errorf("加了主机要重填密钥，不然等于能把密钥寄到别处看：%v", err)
	}
	edit.Kind, edit.Settings = User, oauth
	if _, err := e.Save(ctx, "root", edit, "s"); status(err) != 400 {
		t.Errorf("不能改种类：%v", err)
	}
	if _, err := e.db.Exec(ctx, `insert into sources (name, protocol, credential_id, created_by) values ('s', 'http', $1, 'root')`, id); err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, "root", id); status(err) != 409 {
		t.Errorf("还有来源在用，不能删：%v", err)
	}
	if _, err := e.db.Exec(ctx, `delete from sources`); err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, "root", id); err != nil {
		t.Error(err)
	}
	if n, err := store.Value[int](ctx, e.db, `select count(*) from changes where detail::text like '%SECRET%'`); err != nil || n != 0 {
		t.Errorf("变更记录里不能有密钥：%d %v", n, err)
	}
}

func TestSignedToken(t *testing.T) {
	e := setup(t)
	ctx := t.Context()
	tool := e.add(Credential{Kind: JWT, Settings: Settings{Audience: "orders-service"}}, "")
	if _, err := e.get(tool); err == nil {
		t.Error("还没有签名密钥，应该报错")
	}
	for range 2 { // 第二次检查时钥匙还新，不该再换
		if err := e.RotateKey(ctx, "root", false); err != nil {
			t.Fatal(err)
		}
	}
	e.reload()
	keys := func() jose.JSONWebKeySet {
		w := httptest.NewRecorder()
		e.JWKS(w, nil)
		var set jose.JSONWebKeySet
		if err := json.Unmarshal(w.Body.Bytes(), &set); err != nil {
			t.Fatal(err)
		}
		for _, k := range set.Keys {
			if !k.IsPublic() {
				t.Error("公布出去的只能是公钥")
			}
		}
		return set
	}
	check := func() string {
		t.Helper()
		c, err := e.get(tool)
		if err != nil {
			t.Fatal(err)
		}
		tok, err := jwt.ParseSigned(strings.TrimPrefix(c.Header.Get("Authorization"), "Bearer "), []jose.SignatureAlgorithm{jose.ES256})
		if err != nil {
			t.Fatal(err)
		}
		var std jwt.Claims
		var extra struct {
			Act struct {
				Sub string `json:"sub"`
			} `json:"act"`
		}
		if err := tok.Claims(keys(), &std, &extra); err != nil {
			t.Fatal(err)
		}
		if err := std.Validate(jwt.Expected{Issuer: base, Subject: "alice", AnyAudience: jwt.Audience{"orders-service"}, Time: time.Now()}); err != nil || extra.Act.Sub != "bot" {
			t.Errorf("%+v %+v %v", std, extra, err)
		}
		if ttl := std.Expiry.Time().Sub(std.IssuedAt.Time()); ttl != jwtTTL {
			t.Errorf("有效期 %v", ttl)
		}
		return tok.Headers[0].KeyID
	}
	if n := len(keys().Keys); n != 1 {
		t.Fatalf("应该只有一把钥匙，有 %d 把", n)
	}
	first := check()
	if err := e.RotateKey(ctx, "root", true); err != nil {
		t.Fatal(err)
	}
	e.reload()
	if n := len(keys().Keys); n != 2 || check() != first {
		t.Errorf("刚换的钥匙要先公布，过一阵再用（现在有 %d 把）", n)
	}
	if _, err := e.db.Exec(ctx, `update signing_keys set created_at = created_at - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	e.reload()
	if second := check(); second == first {
		t.Error("过了一阵，应该用新钥匙签")
	}
	if _, err := e.db.Exec(ctx, `update signing_keys set created_at = created_at - interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	if err := e.RotateKey(ctx, "root", true); err != nil {
		t.Fatal(err)
	}
	e.reload()
	if n := len(keys().Keys); n != 2 {
		t.Errorf("早就不用的钥匙要删掉，应该剩 2 把，有 %d 把", n)
	}
}

// TestHandoffToken 服务本身是注册过的智能体时，给它的令牌要能接着往下换；发给普通服务的不行。
func TestHandoffToken(t *testing.T) {
	e := setup(t)
	agent := e.add(Credential{Kind: JWT, Settings: Settings{Audience: gateway.AgentURL(base, "helper")}}, "")
	plain := e.add(Credential{Kind: JWT, Settings: Settings{Audience: "orders-service"}}, "")
	if err := e.RotateKey(t.Context(), "root", false); err != nil {
		t.Fatal(err)
	}
	e.reload()
	e.alice.Via = []string{"@planner"}
	for _, c := range []struct {
		tool     gateway.Tool
		typ, aud string
		ttl      time.Duration
	}{{agent, gateway.AccessToken, base + "/agents/helper", gateway.HandoffTTL}, {plain, "JWT", "orders-service", jwtTTL}} {
		cred, err := e.get(c.tool)
		if err != nil {
			t.Fatal(err)
		}
		var extra struct {
			Act *gateway.Actor `json:"act"`
		}
		typ, std, err := e.Verify(strings.TrimPrefix(cred.Header.Get("Authorization"), "Bearer "), &extra)
		if err != nil || typ != c.typ || !std.Audience.Contains(c.aud) || std.Expiry.Time().Sub(std.IssuedAt.Time()) != c.ttl || std.Subject != "alice" {
			t.Errorf("%s %+v %v", typ, std, err)
		}
		if got := extra.Act.Chain(); !slices.Equal(got, []string{"@planner", "bot"}) {
			t.Errorf("要写全经过了谁：%v", got)
		}
	}

	old, err := e.Sign("JWT", "x", "alice", -time.Hour, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.Verify(old, &struct{}{}); err == nil {
		t.Error("过期的不能用")
	}
	good, _ := e.Sign("JWT", "x", "alice", time.Hour, struct{}{})
	if _, _, err := e.Verify(good[:len(good)-4]+"AAAA", &struct{}{}); err == nil {
		t.Error("改过的不能用")
	}
	if _, err := e.db.Exec(t.Context(), `delete from signing_keys`); err != nil {
		t.Fatal(err)
	}
	e.reload()
	if _, _, err := e.Verify(good, &struct{}{}); err == nil {
		t.Error("钥匙删掉后，用它签的都不能用")
	}

	e.alice = gateway.Caller{User: "@nightly", Agent: "@nightly"}
	if _, err := e.get(e.userTool(fakeidp.New(t))); !errors.Is(err, gateway.ErrNoUser) {
		t.Errorf("要用户本人授权的，独立运行的智能体用不了：%v", err)
	}
}

func TestClientCredentials(t *testing.T) {
	for _, style := range []string{"basic", "post"} {
		t.Run(style, func(t *testing.T) {
			e, idp := setup(t), fakeidp.New(t)
			tool := e.add(Credential{Kind: Client, Settings: Settings{TokenURL: idp.URL + "/token", ClientID: "gateway", AuthStyle: style}}, "gateway-secret")
			first, err := e.get(tool)
			access := strings.TrimPrefix(first.Header.Get("Authorization"), "Bearer ")
			if err != nil || idp.Who(access) != "client:gateway" {
				t.Fatalf("%+v %v", first, err)
			}
			if again, _ := e.get(tool); again.Header.Get("Authorization") != first.Header.Get("Authorization") {
				t.Error("没过期之前，应该一直用同一个")
			}
			if !e.Rejected(t.Context(), e.alice, tool, first) {
				t.Error("应该可以换一个重试")
			}
			if again, _ := e.get(tool); again.Header.Get("Authorization") == first.Header.Get("Authorization") {
				t.Error("后端不认的令牌不能再用")
			}
		})
	}
	t.Run("密钥不对", func(t *testing.T) {
		e, idp := setup(t), fakeidp.New(t)
		tool := e.add(Credential{Kind: Client, Settings: Settings{TokenURL: idp.URL + "/token", ClientID: "gateway"}}, "WRONG")
		if _, err := e.get(tool); err == nil || strings.Contains(err.Error(), "WRONG") {
			t.Errorf("要报错，但不能带出密钥：%v", err)
		}
	})
}

// browse 假装用户的浏览器：打开第三方的授权页，拿回它跳转带来的参数。
func browse(t *testing.T, target string) url.Values {
	t.Helper()
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(target)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	back, err := url.Parse(res.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(back.String(), base+"/connect/callback?") {
		t.Fatalf("第三方跳回 %q（%s）", back, res.Status)
	}
	return back.Query()
}

func (e *env) userTool(idp *fakeidp.IDP) gateway.Tool {
	return e.add(Credential{Kind: User, Settings: Settings{Issuer: idp.URL, AuthorizeURL: idp.URL + "/authorize?access_type=offline", TokenURL: idp.URL + "/token",
		ClientID: "gateway", AuthStyle: "basic", Scopes: []string{"read"}, Resource: "https://api.example.com/mcp"}}, "gateway-secret")
}

func (e *env) connect(tool gateway.Tool) int64 {
	e.t.Helper()
	ctx := e.t.Context()
	_, err := e.get(tool)
	var need *gateway.NeedsLogin
	if !errors.As(err, &need) || !strings.HasPrefix(need.URL, base+"/connect/") || strings.Contains(need.URL, "alice") {
		e.t.Fatalf("没授权过，应该请用户去授权：%v", err)
	}
	link := strings.TrimPrefix(need.URL, base+"/connect/")
	if _, err := e.OpenTicket(link, e.alice.ID+1); status(err) != 403 {
		e.t.Errorf("别人打开这个链接要拦下，不然能把别人的授权骗过来：%v", err)
	}
	if _, err := e.OpenTicket(link+"x", e.alice.ID); status(err) != 400 {
		e.t.Errorf("改过的链接要拦下：%v", err)
	}
	c, err := e.OpenTicket(link, e.alice.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	target, flow, err := e.Start(e.alice.ID, c.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	if !strings.Contains(target, "access_type=offline") {
		e.t.Errorf("授权页地址自带的参数丢了：%s", target)
	}
	q := browse(e.t, target)
	if _, err := e.Finish(ctx, "eve", e.alice.ID+1, flow, q); status(err) != 400 {
		e.t.Errorf("回来的不是同一个人，要拦下：%v", err)
	}
	forged := url.Values{"code": q["code"], "state": {"x"}}
	if _, err := e.Finish(ctx, "alice", e.alice.ID, flow, forged); status(err) != 400 {
		e.t.Errorf("state 对不上要拦下：%v", err)
	}
	mixed := url.Values{"code": q["code"], "state": q["state"], "iss": {"https://evil.example.com"}}
	if _, err := e.Finish(ctx, "alice", e.alice.ID, flow, mixed); status(err) != 400 {
		e.t.Errorf("回答的不是那个授权服务器，要拦下：%v", err)
	}
	for code, want := range map[string]string{"access_denied": "请求已被拒绝", "invalid_scope": "权限范围错误，请联系管理员"} {
		no := url.Values{"error": {code}, "error_description": {"no way"}, "state": q["state"], "iss": q["iss"]}
		if _, err := e.Finish(ctx, "alice", e.alice.ID, flow, no); status(err) != 400 || !strings.HasSuffix(err.Error(), "："+want) {
			e.t.Errorf("%s 要用中文说明：%v", code, err)
		}
	}
	if _, err := e.Finish(ctx, "alice", e.alice.ID, flow, url.Values{"code": {"used"}, "state": q["state"], "iss": q["iss"]}); status(err) != 400 || !strings.HasSuffix(err.Error(), "：授权已失效，请重新授权") {
		e.t.Errorf("授权码用过或过期了，要请用户重新授权：%v", err)
	}
	if _, err := e.Finish(ctx, "alice", e.alice.ID, flow, q); err != nil {
		e.t.Fatal(err)
	}
	return c.ID
}

func TestUserAuthorization(t *testing.T) {
	e, idp := setup(t), fakeidp.New(t)
	ctx := t.Context()
	idp.Login(map[string]any{"sub": "alice-at-idp"})
	tool := e.userTool(idp)
	id := e.connect(tool)
	who := func() string {
		t.Helper()
		c, err := e.get(tool)
		if err != nil {
			t.Fatal(err)
		}
		return idp.Who(strings.TrimPrefix(c.Header.Get("Authorization"), "Bearer "))
	}
	if who() != "alice-at-idp" {
		t.Error("应该拿到这个用户自己的令牌")
	}
	if idp.Resources[0] != "https://api.example.com/mcp" {
		t.Errorf("要写明令牌用在哪个服务上：%v", idp.Resources)
	}
	var need *gateway.NeedsLogin
	if _, err := e.Credentials(ctx, gateway.Caller{ID: e.alice.ID + 1}, "", tool); !errors.As(err, &need) {
		t.Errorf("一个人授权了，不等于别人也授权了：%v", err)
	}
	if n, err := store.Value[int](ctx, e.db, `select count(*) from connections where encode(token, 'escape') like '%at\_%'`); err != nil || n != 0 {
		t.Errorf("库里不能有令牌原文：%d %v", n, err)
	}

	// 后端说令牌无效：标成过期，再取就会刷新。
	used, _ := e.get(tool)
	idp.Expire()
	if !e.Rejected(ctx, e.alice, tool, used) || who() != "alice-at-idp" || idp.Refreshed != 1 {
		t.Errorf("应该刷新一次：%d", idp.Refreshed)
	}
	if !e.Rejected(ctx, e.alice, tool, used) || who() != "alice-at-idp" || idp.Refreshed != 1 {
		t.Errorf("不认的是早就换掉的那个，不用再刷新：%d", idp.Refreshed)
	}

	// 第三方那边撤销了：要请用户重新授权。
	used, _ = e.get(tool)
	idp.Revoke()
	e.Rejected(ctx, e.alice, tool, used)
	if _, err := e.get(tool); !errors.As(err, &need) {
		t.Errorf("刷新不了，应该请用户重新授权：%v", err)
	}
	e.connect(tool)
	if list, err := e.Connections(ctx, e.alice.ID); err != nil || len(list) != 1 || list[0].ConnectedAt == nil {
		t.Errorf("%+v %v", list, err)
	}

	// 用这个人的授权去读接口定义。
	if c, err := e.ForImport(ctx, &id, "api.example.com", &e.alice.ID); err != nil || c.Header == nil {
		t.Errorf("%+v %v", c, err)
	}
	if c, err := e.ForImport(ctx, &id, "raw.example.com", &e.alice.ID); err != nil || c.Header != nil {
		t.Errorf("接口定义放在别处，就不带凭证：%+v %v", c, err)
	}
	if _, err := e.ForImport(ctx, &id, "api.example.com", nil); status(err) != 400 {
		t.Errorf("没说用谁的授权：%v", err)
	}
	if err := e.Disconnect(ctx, "alice", e.alice.ID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ForImport(ctx, &id, "api.example.com", &e.alice.ID); status(err) != 409 {
		t.Errorf("取消授权之后要说清楚该去连接：%v", err)
	}
	if err := e.Disconnect(ctx, "alice", e.alice.ID, id); status(err) != 404 {
		t.Errorf("%v", err)
	}
}

// TestRefreshOnce 两个副本、很多请求同时发现令牌过期，只能刷新一次。
// 假的授权服务器每次刷新都换新的刷新令牌，多刷一次就会失败。
func TestRefreshOnce(t *testing.T) {
	e, idp := setup(t), fakeidp.New(t)
	idp.SetTTL(time.Second) // 不到 30 秒就算快过期了
	tool := e.userTool(idp)
	e.connect(tool)
	idp.SetTTL(time.Hour)
	other := &env{New(e.db, base, http.DefaultClient, http.DefaultClient), t, e.alice}
	other.reload()
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[string]int{}
	for i := range 40 {
		wg.Go(func() {
			c, err := []*env{e, other}[i%2].get(tool)
			mu.Lock()
			defer mu.Unlock()
			got[fmt.Sprint(c.Header.Get("Authorization"), err)]++
		})
	}
	wg.Wait()
	if len(got) != 1 || idp.Refreshed != 1 {
		t.Errorf("应该只刷新一次，大家拿到同一个令牌：刷新 %d 次，%v", idp.Refreshed, got)
	}
}

// TestDiscover 只填第三方 MCP server 的地址，自动找到授权服务器并注册。
func TestDiscover(t *testing.T) {
	e, idp := setup(t), fakeidp.New(t)
	ctx := t.Context()
	open := false
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if open {
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+srv.URL+`/meta", scope="read write"`)
		w.WriteHeader(401)
	})
	kind := "text/plain"
	mux.HandleFunc("/meta", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", kind)
		json.NewEncoder(w).Encode(map[string]any{"resource": srv.URL + "/mcp", "authorization_servers": []string{idp.URL}})
	})
	host := strings.TrimPrefix(srv.URL, "http://")
	third := Credential{Name: "third", Kind: User, Hosts: []string{host}, Settings: Settings{Resource: srv.URL + "/mcp"}}
	if _, err := e.Save(ctx, "root", third, ""); status(err) != 400 || !strings.Contains(err.Error(), srv.URL+"/meta") {
		t.Errorf("对方指的位置读不出来，要说清楚是哪儿：%v", err)
	}
	kind = "application/json"
	id, err := e.Save(ctx, "root", third, "")
	if err != nil {
		t.Fatal(err)
	}
	list, _ := e.List(ctx)
	set := list[0].Settings
	if set.Issuer != idp.URL || set.AuthorizeURL != idp.URL+"/authorize" || !strings.HasPrefix(set.ClientID, "dyn_") || set.AuthStyle != "basic" || !set.CheckIssuer || !slices.Equal(set.Scopes, []string{"read", "write"}) || !list[0].HasSecret {
		t.Errorf("%+v", list[0])
	}
	e.reload()
	target, flow, err := e.Start(e.alice.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Finish(ctx, "alice", e.alice.ID, flow, browse(t, target)); err != nil {
		t.Errorf("自动注册的客户端要能走完授权：%v", err)
	}
	open = true
	if _, err := e.Save(ctx, "root", Credential{Name: "x", Kind: User, Hosts: []string{host}, Settings: Settings{Resource: srv.URL + "/other"}}, ""); status(err) != 400 {
		t.Errorf("不需要授权的服务，要直接说清楚：%v", err)
	}
	w := httptest.NewRecorder()
	e.ClientMetadata(w, nil)
	if !strings.Contains(w.Body.String(), `"client_id":"`+base+`/oauth/client.json"`) || !strings.Contains(w.Body.String(), base+"/connect/callback") {
		t.Errorf("网关自己的注册信息：%s", w.Body)
	}
}

// TestBadKey 有一份凭证解不开，不能拖累其他的。
func TestBadKey(t *testing.T) {
	e := setup(t)
	bad := e.add(Credential{Kind: Header, Settings: Settings{Name: "A"}}, "1")
	good := e.add(Credential{Kind: Header, Settings: Settings{Name: "B"}}, "2")
	if _, err := e.db.Exec(t.Context(), `update credentials set secret = 'xx' where id = (select credential_id from sources where id::text = $1)`, bad.Source); err != nil {
		t.Fatal(err)
	}
	c, err := e.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Use(c); err == nil {
		t.Error("解不开要报错")
	}
	if _, err := e.get(bad); err == nil {
		t.Error("解不开的凭证不能当作没配，否则请求会不带凭证发出去")
	}
	if c, err := e.get(good); err != nil || c.Header.Get("B") != "2" {
		t.Errorf("%+v %v", c, err)
	}
}
