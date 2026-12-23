package identity

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"mcp-gateway/credential"
	"mcp-gateway/gateway"
	"mcp-gateway/internal/fakeidp"
	"mcp-gateway/store"
	"mcp-gateway/store/storetest"
)

func TestMain(m *testing.M) {
	pbkdfRounds = 1000 // 只是为了测试快一点
	storetest.Main(m)
}

const base = "https://mcp.example.com"

func setup(t *testing.T, oidc *OIDC) *Service {
	t.Helper()
	db := storetest.New(t)
	keys := credential.New(db, base, http.DefaultClient, http.DefaultClient)
	if err := keys.RotateKey(t.Context(), "root", false); err != nil {
		t.Fatal(err)
	}
	c, err := keys.Load(t.Context())
	if err == nil {
		err = keys.Use(c)
	}
	if err != nil {
		t.Fatal(err)
	}
	return New(db, Config{BaseURL: base, OIDC: oidc, HTTP: http.DefaultClient, Internal: http.DefaultClient, Keys: keys, Known: func(s string) bool { return s == "orders" || s == "users" }})
}

func (s *Service) mustUser(t *testing.T, name string, roles ...string) *User {
	t.Helper()
	id, err := s.CreateLocal(t.Context(), "test", name, "correct horse", roles)
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.user(t.Context(), `u.id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// status 取出要告诉用户的错误的状态码。不是这种错误就返回 0。
func status(err error) int {
	var p *store.Problem
	if errors.As(err, &p) {
		return p.Status
	}
	return 0
}

func TestLocalAccount(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	ctx := t.Context()
	admin := s.mustUser(t, "root", Admin)
	u := s.mustUser(t, " Alice@Example.com ", "sales", "", "sales")
	if u.Name != "alice@example.com" || !slices.Equal(u.Roles, []string{"sales"}) {
		t.Errorf("名字要统一成小写，角色要去重：%+v", u)
	}
	for name, c := range map[string]struct {
		user, pass string
		want       int
	}{
		"重名":    {"ALICE@example.com", "correct horse", 409},
		"口令太短":  {"bob", "short", 400},
		"名字有空格": {"a b", "correct horse", 400},
	} {
		if _, err := s.CreateLocal(ctx, "test", c.user, c.pass, nil); status(err) != c.want {
			t.Errorf("%s：应该是 %d，得到 %v", name, c.want, err)
		}
	}

	if _, err := s.Login(ctx, "alice@example.com", "wrong", "1.1.1.1"); status(err) != 401 {
		t.Errorf("口令不对：%v", err)
	}
	if _, err := s.Login(ctx, "nobody", "correct horse", "1.1.1.1"); status(err) != 401 {
		t.Errorf("没有这个人，要回同样的错：%v", err)
	}
	got, err := s.Login(ctx, "Alice@example.com", "correct horse", "1.1.1.1")
	if err != nil || got.ID != u.ID || got.LastLoginAt == nil {
		t.Fatalf("%+v %v", got, err)
	}

	session, err := s.NewSession(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Session(ctx, session); err != nil || got == nil || got.ID != u.ID {
		t.Errorf("%+v %v", got, err)
	}
	if got, _ := s.Session(ctx, "made-up"); got != nil {
		t.Error("编造的登录状态不能用")
	}

	if err := s.ChangePassword(ctx, u, "wrong", "another password"); status(err) != 400 {
		t.Errorf("旧口令不对不能改：%v", err)
	}
	if err := s.ChangePassword(ctx, u, "correct horse", "another password"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Session(ctx, session); got != nil {
		t.Error("改了口令，原来的登录状态要作废")
	}
	if _, err := s.Login(ctx, u.Name, "another password", "1.1.1.1"); err != nil {
		t.Errorf("新口令要能登录：%v", err)
	}
	for password, want := range map[string]bool{"another password": true, "correct horse": false} {
		if got, err := s.HasPassword(ctx, u.Name, password); err != nil || got != want {
			t.Errorf("现在的口令是不是 %q：%v %v", password, got, err)
		}
	}
	if got, err := s.HasPassword(ctx, "nobody", "another password"); err != nil || got {
		t.Errorf("没有这个人：%v %v", got, err)
	}

	session, _ = s.NewSession(ctx, u.ID)
	if err := s.Update(ctx, admin, u.ID, []string{Viewer}, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Session(ctx, session); got != nil {
		t.Error("停用之后，登录状态要作废")
	}
	if _, err := s.Login(ctx, u.Name, "another password", "1.1.1.1"); status(err) != 401 {
		t.Errorf("停用之后不能再登录：%v", err)
	}
	if err := s.Update(ctx, admin, admin.ID, []string{Viewer}, false); status(err) != 409 {
		t.Errorf("管理员不能把自己关在门外：%v", err)
	}
	if err := s.Update(ctx, admin, 999, nil, false); status(err) != 404 {
		t.Errorf("没有这个人：%v", err)
	}
	if _, err := s.CreateLocal(ctx, "test", "@support", "correct horse", nil); status(err) != 400 {
		t.Errorf("@ 开头的写法只留给注册过的智能体：%v", err)
	}
	n, err := store.Value[int](ctx, s.db, `select count(*) from changes where target = 'alice@example.com'`)
	if err != nil || n != 3 {
		t.Errorf("新建、改口令、停用都要有记录：%d %v", n, err)
	}
}

func TestSignUp(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	ctx := t.Context()
	const pass = "correct horse"
	if err := s.SignUp(ctx, "alice", pass, "张三", "1.1.1.1"); status(err) != 404 {
		t.Errorf("没开放就不能注册：%v", err)
	}
	s.signUp = true
	if err := s.SignUp(ctx, "alice", pass, "张三", "1.1.1.1"); status(err) != 409 {
		t.Errorf("还没有管理员，没人能审核：%v", err)
	}
	s.mustUser(t, "root", Admin)
	for name, c := range map[string]struct {
		user, pass, note string
		want             int
	}{
		"重名":      {"ROOT", pass, "张三", 409},
		"密码太短":    {"alice", "short", "张三", 400},
		"没写是谁":    {"alice", pass, "  ", 400},
		"像字母的字符":  {"аlice", pass, "张三", 400}, // 第一个是西里尔字母
		"用户名里有空格": {"al ice", pass, "张三", 400},
		"像智能体的名字": {"@alice", pass, "张三", 400},
	} {
		if err := s.SignUp(ctx, c.user, c.pass, c.note, "ip of "+name); status(err) != c.want {
			t.Errorf("%s：应该是 %d，得到 %v", name, c.want, err)
		}
	}
	if err := s.SignUp(ctx, " Alice@Example.com ", pass, " 张三，支付组 ", "1.1.1.1"); err != nil {
		t.Fatal(err)
	}
	list, err := s.Users(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	u := list[0]
	if u.Name != "alice@example.com" || !u.Pending || !u.Disabled || u.Note != "张三，支付组" || len(u.Roles) != 0 {
		t.Errorf("待审核的排在最前面，没有任何角色：%+v", u)
	}

	// 审核之前登录不了。只有密码对的人才知道在等审核。
	if _, err := s.Login(ctx, u.Name, pass, "1.1.1.1"); status(err) != 403 || !strings.Contains(err.Error(), "等待管理员审核") {
		t.Errorf("%v", err)
	}
	if _, err := s.Login(ctx, u.Name, "wrong", "1.1.1.1"); status(err) != 401 {
		t.Errorf("密码错的时候不能说漏：%v", err)
	}

	if err := s.Approve(ctx, "root", u.ID, []string{"sales"}); err != nil {
		t.Fatal(err)
	}
	if u, err := s.Login(ctx, u.Name, pass, "1.1.1.1"); err != nil || !slices.Equal(u.Roles, []string{"sales"}) {
		t.Errorf("通过后就能登录：%+v %v", u, err)
	}
	for name, err := range map[string]error{"再通过一次": s.Approve(ctx, "root", u.ID, nil), "通过后再驳回": s.Reject(ctx, "root", u.ID), "驳回正式的账号": s.Reject(ctx, "root", list[1].ID)} {
		if status(err) != 409 {
			t.Errorf("%s：%v", name, err)
		}
	}

	// 驳回后，同一个名字可以再来
	for range 2 {
		if err := s.SignUp(ctx, "bob", pass, "李四", "2.2.2.2"); err != nil {
			t.Fatal(err)
		}
		list, _ := s.Users(ctx)
		if err := s.Reject(ctx, "root", list[0].ID); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := store.Value[int](ctx, s.db, `select count(*) from changes where action in ('申请注册', '通过注册申请', '驳回注册申请')`); n != 6 {
		t.Errorf("申请、通过、驳回都要记下来：%d", n)
	}

	var last error
	for i := range signUpsPerMin + 1 {
		last = s.SignUp(ctx, fmt.Sprintf("many%d", i), pass, "王五", "3.3.3.3")
	}
	if status(last) != 429 {
		t.Errorf("同一个地方一直注册要拦下：%v", last)
	}
	if _, err := s.db.Exec(ctx, `insert into users (name, disabled, pending) select 'fill' || i, true, true from generate_series(1, $1) i`, maxPending); err != nil {
		t.Fatal(err)
	}
	if err := s.SignUp(ctx, "late", pass, "赵六", "4.4.4.4"); status(err) != 429 {
		t.Errorf("待审核的太多了要拦下：%v", err)
	}
}

func TestLoginRateLimit(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	s.mustUser(t, "alice")
	var last error
	for range triesPerMin + 1 {
		_, last = s.Login(t.Context(), "alice", "wrong", "1.1.1.1")
	}
	if status(last) != 429 {
		t.Errorf("一直试错口令要被拦下：%v", last)
	}
	if _, err := s.Login(t.Context(), "bob", "wrong", "2.2.2.2"); status(err) != 401 {
		t.Errorf("不能影响别人：%v", err)
	}
}

// quick 用网关核心的那种问法问一遍，结果要和 Decide 一样。
func quick(rules []Policy, c gateway.Caller, server, tool string, write bool) bool {
	var s Service
	s.SetPolicies(rules)
	return s.Allow(c)(server, gateway.Published{Tool: gateway.Tool{Name: tool, Write: write}})
}

func TestDecide(t *testing.T) {
	rules := []Policy{
		{Subject: "role:sales", Agent: "*", Server: "orders", Tool: "get_*", Access: "read", Effect: "allow"},
		{Subject: "user:bob", Agent: "bot-*", Server: "*", Tool: "*", Access: "all", Effect: "allow"},
		{Subject: "*", Agent: "*", Server: "orders", Tool: "delete_?", Access: "write", Effect: "deny"},
	}
	alice := gateway.Caller{User: "alice", Agent: "claude", Roles: []string{"sales"}}
	bob := gateway.Caller{User: "bob", Agent: "bot-1"}
	only := bob
	only.Servers = []string{"users"}
	for name, c := range map[string]struct {
		caller       gateway.Caller
		server, tool string
		write, want  bool
	}{
		"角色放行":             {alice, "orders", "get_order", false, true},
		"只放行了读":            {alice, "orders", "get_order", true, false},
		"换个 server 就不行":    {alice, "users", "get_order", false, false},
		"换个工具就不行":          {alice, "orders", "list", false, false},
		"按人放行":             {bob, "orders", "create", true, true},
		"换个 agent 就不行":     {gateway.Caller{User: "bob", Agent: "claude"}, "orders", "create", true, false},
		"有拒绝就拒绝":           {bob, "orders", "delete_1", true, false},
		"拒绝规则只管它写的那些":      {bob, "orders", "delete_12", true, true},
		"令牌限定了 server":     {only, "orders", "create", true, false},
		"令牌允许的 server 还能用": {only, "users", "create", true, true},
		"谁都没提到的人":          {gateway.Caller{User: "eve"}, "orders", "get_order", false, false},
	} {
		if got, by := Decide(rules, c.caller, c.server, c.tool, c.write); got != c.want || got && by == nil {
			t.Errorf("%s：得到 %v（%+v）", name, got, by)
		}
		if got := quick(rules, c.caller, c.server, c.tool, c.write); got != c.want {
			t.Errorf("%s：先挑规则再核对，得到 %v", name, got)
		}
	}

	chain := []Policy{
		{Subject: "*", Agent: "@support", Server: "orders", Tool: "*", Access: "all", Effect: "allow"},
		{Subject: "agent", Agent: "@night", Server: "orders", Tool: "get_*", Access: "read", Effect: "allow"},
		{Subject: "*", Agent: "@old", Server: "*", Tool: "*", Access: "all", Effect: "deny"},
	}
	for name, c := range map[string]struct {
		caller gateway.Caller
		tool   string
		want   bool
	}{
		"直接来的是注册过的":       {gateway.Caller{User: "alice", Agent: "@support"}, "create", true},
		"自称的名字对不上":        {gateway.Caller{User: "alice", Agent: "support"}, "create", false},
		"经过它再转一手，不算它来的":   {gateway.Caller{User: "alice", Agent: "@planner", Via: []string{"@support"}}, "create", false},
		"别人转给它，算它来的":      {gateway.Caller{User: "alice", Agent: "@support", Via: []string{"@planner"}}, "create", true},
		"中间经过了被禁止的":       {gateway.Caller{User: "alice", Agent: "@support", Via: []string{"@old", "@planner"}}, "create", false},
		"所有用户不包括独立运行的智能体": {gateway.Caller{User: "@support", Agent: "@support"}, "create", false},
		"独立运行的要专门写一条":     {gateway.Caller{User: "@night", Agent: "@night"}, "get_order", true},
		"那一条只管独立运行的时候":    {gateway.Caller{User: "alice", Agent: "@night"}, "get_order", false},
		"独立运行的也受禁止规则约束":   {gateway.Caller{User: "@old", Agent: "@night", Via: []string{"@old"}}, "get_order", false},
		"独立运行的只能用规则里写的那些": {gateway.Caller{User: "@night", Agent: "@night"}, "create", false},
	} {
		write := !strings.HasPrefix(c.tool, "get_")
		if got, _ := Decide(chain, c.caller, "orders", c.tool, write); got != c.want {
			t.Errorf("%s：得到 %v", name, got)
		}
		if got := quick(chain, c.caller, "orders", c.tool, write); got != c.want {
			t.Errorf("%s：先挑规则再核对，得到 %v", name, got)
		}
	}
	for _, c := range []struct {
		pattern, s string
		want       bool
	}{{"*", "", true}, {"a*c", "abbbc", true}, {"a*c", "abbbd", false}, {"*b*b", "abab", true}, {"?", "", false}, {"订单*", "订单查询", true}, {"", "a", false}, {"a**", "a", true}} {
		if glob(c.pattern, c.s) != c.want {
			t.Errorf("glob(%q, %q) 应该是 %v", c.pattern, c.s, c.want)
		}
	}
}

func TestPolicies(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	ctx := t.Context()
	for name, p := range map[string]Policy{
		"没写管谁":      {Subject: "", Access: "all", Effect: "allow"},
		"没写名字":      {Subject: "user:", Access: "all", Effect: "allow"},
		"不认识的种类":    {Subject: "team:a", Access: "all", Effect: "allow"},
		"范围不对":      {Subject: "*", Access: "x", Effect: "allow"},
		"智能体不存在":    {Subject: "*", Agent: "@nope", Access: "all", Effect: "allow"},
		"自称的不能独立运行": {Subject: "agent", Agent: "bot", Access: "all", Effect: "allow"},
	} {
		if _, err := s.AddPolicy(ctx, "root", p); status(err) != 400 {
			t.Errorf("%s：应该拒绝，得到 %v", name, err)
		}
	}
	id, err := s.AddPolicy(ctx, "root", Policy{Subject: " user: Alice ", Server: "orders", Access: "all", Effect: "allow"})
	if err != nil {
		t.Fatal(err)
	}
	rules, err := s.Policies(ctx)
	if err != nil || len(rules) != 1 || rules[0].Subject != "user:alice" || rules[0].Agent != "*" {
		t.Fatalf("%+v %v", rules, err)
	}
	tool := gateway.Published{Tool: gateway.Tool{Name: "x"}}
	if s.Allow(gateway.Caller{User: "alice"})("orders", tool) {
		t.Error("规则还没装上，应该拒绝")
	}
	s.SetPolicies(rules)
	if !s.Allow(gateway.Caller{User: "alice"})("orders", tool) {
		t.Error("装上规则之后应该放行")
	}
	if err := s.DeletePolicy(ctx, "root", id); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePolicy(ctx, "root", id); status(err) != 404 {
		t.Errorf("删第二次应该说没有：%v", err)
	}
	for _, subject := range []string{"*", "role:sales", "agent"} {
		if _, err := s.AddPolicy(ctx, "root", Policy{Subject: subject, Access: "all", Effect: "allow"}); err != nil {
			t.Fatal(err)
		}
	}
	targets, err := store.Value[string](ctx, s.db, `select string_agg(target, ',' order by id) from changes where action like '%访问策略'`)
	if want := "alice,alice,所有用户,角色 sales,智能体（机器身份）"; err != nil || targets != want {
		t.Errorf("审计日志里的对象要写成人看得懂的：%s %v", targets, err)
	}
}

func TestPersonalToken(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	ctx := t.Context()
	admin, u := s.mustUser(t, "root", Admin), s.mustUser(t, "alice", "sales")
	if _, err := s.CreateToken(ctx, u, " ", nil, 1); status(err) != 400 {
		t.Errorf("要起名字：%v", err)
	}
	if _, err := s.CreateToken(ctx, u, "x", nil, 999); status(err) != 400 {
		t.Errorf("有效期太长：%v", err)
	}
	token, err := s.CreateToken(ctx, u, "我的 agent", nil, 30)
	if err != nil {
		t.Fatal(err)
	}
	c, expires, err := s.Verify(ctx, token, base+"/orders/mcp")
	if err != nil || c.ID != u.ID || c.User != "alice" || c.Agent != "我的 agent" || !slices.Equal(c.Roles, []string{"sales"}) || c.Servers != nil || time.Until(expires) < 29*24*time.Hour {
		t.Fatalf("%+v %v %v", c, expires, err)
	}
	if _, err := s.CreateToken(ctx, u, "x", []string{gateway.DiscoverSlug, "orders"}, 30); status(err) != 400 || !strings.Contains(err.Error(), `"orders" 不存在`) {
		t.Errorf("没有的 MCP Server 要拒绝：%v", err)
	}
	if _, err := store.Value[string](ctx, s.db, `insert into servers (slug, created_by) values ('orders', 'root') returning slug`); err != nil {
		t.Fatal(err)
	}
	limited, err := s.CreateToken(ctx, u, "只能查订单", []string{"orders"}, 30)
	if err != nil {
		t.Fatal(err)
	}
	if c, _, err := s.Verify(ctx, limited, base+"/orders/mcp"); err != nil || !slices.Equal(c.Servers, []string{"orders"}) {
		t.Errorf("%+v %v", c, err)
	}
	if _, _, err := s.Verify(ctx, limited, base+"/all/mcp"); err != nil {
		t.Errorf("按需查找的入口要能进，里面再按 server 过滤：%v", err)
	}
	if _, _, err := s.Verify(ctx, limited, base+"/users/mcp"); err == nil {
		t.Error("限定了 server 的令牌，不能用在别处")
	}
	for _, bad := range []string{"", "abc", accessPrefix + "AAAA", refreshPrefix + "AAAA"} {
		if _, _, err := s.Verify(ctx, bad, base+"/orders/mcp"); err == nil {
			t.Errorf("%q 应该被拒绝", bad)
		}
	}
	if n, err := store.Value[int](ctx, s.db, `select count(*) from tokens where position($1 in encode(hash, 'escape')) > 0`, token[4:]); err != nil || n != 0 {
		t.Errorf("库里不能有令牌原文：%d %v", n, err)
	}

	list, err := s.Tokens(ctx, u.ID)
	if err != nil || len(list) != 2 || list[1].UsedAt == nil {
		t.Fatalf("%+v %v", list, err)
	}
	if err := s.RevokeToken(ctx, admin, list[1].ID); status(err) != 404 {
		t.Errorf("不能撤别人的令牌：%v", err)
	}
	if err := s.RevokeToken(ctx, u, list[1].ID); err != nil {
		t.Fatal(err)
	}
	s.Forget() // 收到通知后会做这一步
	if _, _, err := s.Verify(ctx, token, base+"/orders/mcp"); err == nil {
		t.Error("撤销之后不能再用")
	}
	if err := s.Update(ctx, admin, u.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	s.Forget()
	if _, _, err := s.Verify(ctx, limited, base+"/orders/mcp"); err == nil {
		t.Error("人停用了，他的令牌也不能再用")
	}
}

// TestDatabaseDown 数据库连不上时，最近用过的令牌还能用一阵，没见过的一律不行。
func TestDatabaseDown(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	ctx := t.Context()
	u := s.mustUser(t, "alice")
	seen, _ := s.CreateToken(ctx, u, "a", nil, 30)
	fresh, _ := s.CreateToken(ctx, u, "b", nil, 30)
	short, _ := s.CreateToken(ctx, u, "c", nil, 30)
	if _, err := s.db.Exec(ctx, `update tokens set expires_at = now() + interval '1 second' where name = 'c'`); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{seen, short} {
		if _, _, err := s.Verify(ctx, token, base+"/orders/mcp"); err != nil {
			t.Fatal(err)
		}
	}
	s.db.Close()
	time.Sleep(1100 * time.Millisecond)
	if _, _, err := s.Verify(ctx, short, base+"/orders/mcp"); err == nil {
		t.Error("到期的令牌，就算刚刚验过也不能再用")
	}
	age := func(d time.Duration) {
		s.tokens.mu.Lock()
		defer s.tokens.mu.Unlock()
		for k, v := range s.tokens.m {
			v.at = time.Now().Add(-d)
			s.tokens.m[k] = v
		}
	}
	age(tokenGrace / 2)
	if _, _, err := s.Verify(ctx, seen, base+"/orders/mcp"); err != nil {
		t.Errorf("最近验过的令牌应该还能用：%v", err)
	}
	if _, _, err := s.Verify(ctx, fresh, base+"/orders/mcp"); err == nil || !errors.Is(err, gateway.ErrUnavailable) {
		t.Errorf("没见过的令牌不能放行，而且要说清楚是网关的问题：%v", err)
	}
	age(tokenGrace * 2)
	if _, _, err := s.Verify(ctx, seen, base+"/orders/mcp"); err == nil {
		t.Error("太久没核对过的令牌不能再用")
	}
}

func TestCompanyLogin(t *testing.T) {
	t.Parallel()
	idp := fakeidp.New(t)
	s := setup(t, &OIDC{Issuer: idp.URL, ClientID: "gateway", ClientSecret: "gateway-secret", RolesClaim: "realm_access.roles", RoleMap: map[string]string{"platform": Admin}, HTTP: http.DefaultClient})
	ctx := t.Context()
	tamper := func(*LoginFlow) {}
	login := func() (*User, error) {
		t.Helper()
		target, flow, err := s.StartLogin(ctx, "/")
		if err != nil {
			t.Fatal(err)
		}
		res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(target)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		back, err := url.Parse(res.Header.Get("Location"))
		if err != nil || !strings.HasPrefix(back.String(), base+"/login/callback?") {
			t.Fatalf("跳回 %q %v", back, err)
		}
		wrong := flow
		wrong.State = "x"
		if _, err := s.FinishLogin(ctx, wrong, back.Query()); status(err) != 400 {
			t.Errorf("state 对不上要拒绝：%v", err)
		}
		if _, err := s.FinishLogin(ctx, flow, url.Values{"error": {"access_denied"}, "error_description": {"no way"}, "state": back.Query()["state"]}); status(err) != 400 || err.Error() != "登录失败：请求已被拒绝" {
			t.Errorf("登录被拒绝，要用中文说明：%v", err)
		}
		tamper(&flow)
		return s.FinishLogin(ctx, flow, back.Query())
	}
	idp.Login(map[string]any{"sub": "7", "email": "Alice@Example.com", "email_verified": true, "realm_access": map[string]any{"roles": []string{"platform", "sales", "admin"}}})
	u, err := login()
	if err != nil || u.Name != "alice@example.com" || u.Local || !slices.Equal(u.ClaimRoles, []string{Admin, "platform", "sales"}) || !u.Is(Editor) {
		t.Fatalf("%+v %v", u, err)
	}
	tamper = func(f *LoginFlow) { f.Nonce = "x" }
	if _, err := login(); status(err) != 400 {
		t.Errorf("登录结果不是给这一次的，要拒绝：%v", err)
	}
	tamper = func(*LoginFlow) {}
	idp.Login(map[string]any{"sub": "7", "email": "alice@example.com", "realm_access": map[string]any{"roles": []string{"admin"}}})
	if again, err := login(); err != nil || again.ID != u.ID || again.Is(Viewer) {
		t.Errorf("同一个人再来要认得，角色跟着变；登录系统里恰好叫 admin 的组不能直接变成管理员：%+v %v", again, err)
	}
	idp.Login(map[string]any{"sub": "8", "email": "alice@example.com"})
	if _, err := login(); status(err) != 409 {
		t.Errorf("另一个人用了同样的邮箱，不能登进别人的账号：%v", err)
	}
	s.mustUser(t, "root", Admin)
	idp.Login(map[string]any{"sub": "9", "email": "root"})
	if _, err := login(); status(err) != 409 {
		t.Errorf("和本地账号重名，不能登进本地账号：%v", err)
	}
	idp.Login(map[string]any{"sub": "10", "email": "eve@example.com", "email_verified": false})
	if _, err := login(); status(err) != 403 {
		t.Errorf("没验证过的邮箱不能用：%v", err)
	}
	if _, err := s.Login(ctx, "alice@example.com", "", "1.1.1.1"); status(err) != 401 {
		t.Errorf("企业 IdP 的人没有本地口令：%v", err)
	}

	// agent 直接拿公司签的令牌来。
	verify := func(claims map[string]any) (gateway.Caller, error) {
		c, _, err := s.Verify(ctx, idp.Sign(t, claims), base+"/orders/mcp")
		return c, err
	}
	c, err := verify(map[string]any{"sub": "7", "email": "alice@example.com", "aud": base + "/orders/mcp", "azp": "cli", "act": map[string]any{"sub": "bot"}, "realm_access": map[string]any{"roles": []string{"sales"}}})
	if err != nil || c.ID != u.ID || c.Agent != "bot" || !slices.Equal(c.Roles, []string{"sales"}) {
		t.Errorf("%+v %v", c, err)
	}
	if c, err := verify(map[string]any{"sub": "svc-1", "aud": base + "/orders/mcp", "client_id": "svc"}); err != nil || c.User != "svc-1" || c.Agent != "svc" || c.ID == 0 {
		t.Errorf("程序自己的令牌没有邮箱，用编号当名字：%+v %v", c, err)
	}
	if _, err := verify(map[string]any{"sub": "7", "email": "alice@example.com", "aud": "https://other.example.com"}); err == nil {
		t.Error("签发给别的服务的令牌不能收")
	}
	if _, err := verify(map[string]any{"sub": "7", "email": "alice@example.com", "aud": base + "/orders/mcp", "exp": time.Now().Add(-time.Hour).Unix()}); err == nil {
		t.Error("过期的令牌不能收")
	}
	if _, _, err := s.Verify(ctx, fakeidp.New(t).Sign(t, map[string]any{"sub": "7", "aud": base + "/orders/mcp"}), base+"/orders/mcp"); err == nil {
		t.Error("别的登录系统签的令牌不能收")
	}
	if err := s.Update(ctx, s.mustUser(t, "root2", Admin), u.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	s.Forget()
	if _, err := verify(map[string]any{"sub": "7", "email": "alice@example.com", "aud": base + "/orders/mcp"}); err == nil {
		t.Error("在网关里停用了的人，拿公司的令牌来也不行")
	}
}

func post(h http.HandlerFunc, form url.Values) (int, map[string]any) {
	r := httptest.NewRequest("POST", "/", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestAuthServer(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	ctx := t.Context()
	u := s.mustUser(t, "alice", "sales")
	register := func(body string) (int, map[string]any) {
		r := httptest.NewRequest("POST", "/oauth/register", strings.NewReader(body))
		w := httptest.NewRecorder()
		s.Register(w, r)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	for _, bad := range []string{`{}`, `x`, `{"redirect_uris":["http://evil.example.com/cb"]}`, `{"redirect_uris":["javascript:alert(1)"]}`, `{"redirect_uris":["https://a.example.com/#x"]}`} {
		if code, _ := register(bad); code != 400 {
			t.Errorf("%s 应该被拒绝", bad)
		}
	}
	code, c := register(`{"redirect_uris":["http://127.0.0.1:1234/cb","cursor://anysphere.cursor/cb"],"client_name":"Claude\u202e Code"}`)
	if code != 201 || c["client_name"] != "Claude Code" {
		t.Fatalf("%d %v", code, c)
	}
	client := c["client_id"].(string)

	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	req := func(change ...string) url.Values {
		q := url.Values{"client_id": {client}, "response_type": {"code"}, "redirect_uri": {"http://127.0.0.1:9999/cb"}, "state": {"s1"},
			"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {base + "/orders/mcp"}}
		for i := 0; i < len(change); i += 2 {
			q.Set(change[i], change[i+1])
		}
		return q
	}
	for name, q := range map[string]url.Values{
		"不认识的客户端": req("client_id", "c_x"), "跳去别的地方": req("redirect_uri", "https://evil.example.com/cb"),
		"端口之外也不同": req("redirect_uri", "http://127.0.0.1:9999/other"),
	} {
		if a, back, err := s.ParseAuth(ctx, u, q); status(err) != 400 || a != nil || back != "" {
			t.Errorf("%s：要在网页上报错，绝不能跳走：%v %q %v", name, a, back, err)
		}
	}
	for name, c := range map[string]struct {
		q    url.Values
		want string
	}{
		"没有 PKCE":     {req("code_challenge", ""), "invalid_request"},
		"不存在的 server": {req("resource", base+"/nope/mcp"), "invalid_target"},
		"别的网站":        {req("resource", "https://other.example.com/orders/mcp"), "invalid_target"},
		"不支持的流程":      {req("response_type", "token"), "unsupported_response_type"},
	} {
		a, back, err := s.ParseAuth(ctx, u, c.q)
		if err != nil || a != nil || !strings.Contains(back, "error="+c.want) || !strings.Contains(back, "state=s1") || !strings.HasPrefix(back, "http://127.0.0.1:9999/cb?") {
			t.Errorf("%s：%v %q %v", name, a, back, err)
		}
	}

	grant := func() string {
		t.Helper()
		a, back, err := s.ParseAuth(ctx, u, req())
		if err != nil || back != "" || a.Server() != "orders" || a.Target() != "本机应用" {
			t.Fatalf("%+v %q %v", a, back, err)
		}
		if _, err := s.Grant(&User{ID: u.ID + 1}, a); status(err) != 400 {
			t.Errorf("别人不能替他同意：%v", err)
		}
		to, err := s.Grant(u, a)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := url.Parse(to)
		if b.Query().Get("iss") != base || b.Query().Get("state") != "s1" {
			t.Errorf("跳回地址缺东西：%s", to)
		}
		return b.Query().Get("code")
	}
	redeem := func(code string, change ...string) (int, map[string]any) {
		f := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}, "client_id": {client}, "redirect_uri": {"http://127.0.0.1:9999/cb"}, "resource": {base + "/orders/mcp"}}
		for i := 0; i < len(change); i += 2 {
			f.Set(change[i], change[i+1])
		}
		return post(s.Token, f)
	}
	for name, change := range map[string][]string{
		"PKCE 对不上": {"code_verifier", "wrong"}, "换了客户端": {"client_id", "c_x"}, "换了跳转地址": {"redirect_uri", "http://127.0.0.1:1/cb"}, "换了 server": {"resource", base + "/users/mcp"},
	} {
		if code, out := redeem(grant(), change...); code != 400 || out["error"] != "invalid_grant" {
			t.Errorf("%s：%d %v", name, code, out)
		}
	}
	first := grant()
	code, tok := redeem(first)
	if code != 200 || tok["token_type"] != "Bearer" || tok["expires_in"].(float64) < 3500 {
		t.Fatalf("%d %v", code, tok)
	}
	access, refresh := tok["access_token"].(string), tok["refresh_token"].(string)
	who, _, err := s.Verify(ctx, access, base+"/orders/mcp")
	if err != nil || who.User != "alice" || who.Agent != "Claude Code" {
		t.Errorf("%+v %v", who, err)
	}
	if _, _, err := s.Verify(ctx, access, base+"/users/mcp"); err == nil {
		t.Error("给 orders 签的令牌不能用在 users 上")
	}
	if _, _, err := s.Verify(ctx, refresh, base+"/orders/mcp"); err == nil {
		t.Error("刷新令牌不能当访问令牌用")
	}

	renew := func(token, client string) (int, map[string]any) {
		return post(s.Token, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}, "client_id": {client}})
	}
	if code, _ := renew(refresh, "c_x"); code != 400 {
		t.Error("别的客户端不能用这个刷新令牌")
	}
	code, tok2 := renew(refresh, client)
	if code != 200 || tok2["refresh_token"] == refresh {
		t.Fatalf("%d %v", code, tok2)
	}
	if code, _ := renew(refresh, client); code != 200 {
		t.Error("没收到上次的回答，马上重试应该成功")
	}
	if list, err := s.Tokens(ctx, u.ID); err != nil || len(list) != 1 || list[0].Name != "Claude Code" {
		t.Errorf("一次登录只算一条，不管换过几次令牌：%+v %v", list, err)
	}
	if _, err := s.db.Exec(ctx, `update tokens set used_at = now() - interval '1 hour' where hash = $1`, digest(refresh)); err != nil {
		t.Fatal(err)
	}
	if code, _ := renew(refresh, client); code != 400 {
		t.Error("早就换过的刷新令牌不能再用")
	}
	s.Forget()
	if _, _, err := s.Verify(ctx, tok2["access_token"].(string), base+"/orders/mcp"); err == nil {
		t.Error("旧刷新令牌又出现，说明被偷了，整个授权都要作废")
	}

	stolen := grant()
	_, tok = redeem(stolen)
	if code, _ := redeem(stolen); code != 400 {
		t.Error("授权码只能用一次")
	}
	s.Forget()
	if _, _, err := s.Verify(ctx, tok["access_token"].(string), base+"/orders/mcp"); err == nil {
		t.Error("授权码被用了第二次，第一次发的令牌也要作废")
	}

	_, tok = redeem(grant())
	if code, _ := post(s.Revoke, url.Values{"token": {tok["refresh_token"].(string)}, "client_id": {client}}); code != 200 {
		t.Error("交还授权应该成功")
	}
	s.Forget()
	if _, _, err := s.Verify(ctx, tok["access_token"].(string), base+"/orders/mcp"); err == nil {
		t.Error("交还之后不能再用")
	}
	if code, out := post(s.Token, url.Values{"grant_type": {"password"}}); code != 400 || out["error"] != "unsupported_grant_type" {
		t.Errorf("%d %v", code, out)
	}
}

// TestClientMetadata 客户端用网址当编号时，去那个网址读它的注册信息。
func TestClientMetadata(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	doc := map[string]any{"client_name": "网页客户端", "redirect_uris": []string{"https://app.example.com/cb", "javascript:alert(1)"}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(doc) }))
	t.Cleanup(srv.Close)
	s.http = srv.Client()
	id := srv.URL + "/client.json"
	if site := (&AuthRequest{Client: id}).Site(); site != strings.TrimPrefix(srv.URL, "https://") {
		t.Errorf("同意页上要写出客户端的网站：%q", site)
	}
	if site := (&AuthRequest{Client: "c_1", Name: "https://claude.ai"}).Site(); site != "" {
		t.Errorf("自己注册的客户端没有核对过的网站：%q", site)
	}
	if _, err := s.client(t.Context(), id); status(err) != 400 {
		t.Errorf("文件里没写自己的编号，不能信：%v", err)
	}
	doc["client_id"] = id
	c, err := s.client(t.Context(), id)
	if err != nil || c.Name != "网页客户端" || !slices.Equal(c.RedirectURIs, []string{"https://app.example.com/cb"}) {
		t.Errorf("%+v %v", c, err)
	}
	if _, err := s.client(t.Context(), srv.URL); status(err) != 400 {
		t.Errorf("只有主机名的网址不能当编号：%v", err)
	}
}
