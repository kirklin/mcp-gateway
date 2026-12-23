package identity

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"mcp-gateway/gateway"
	"mcp-gateway/internal/fakeidp"
)

// register 注册一个用密钥的智能体。
func (s *Service) register(t *testing.T, in AgentInput) string {
	t.Helper()
	secret, err := s.SaveAgent(t.Context(), "root", true, in)
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// ask 用某个智能体的身份要令牌。
func (s *Service) ask(id, secret string, form ...string) (int, map[string]any) {
	f := url.Values{}
	for i := 0; i < len(form); i += 2 {
		f.Add(form[i], form[i+1])
	}
	r := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(f.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if id != "" {
		r.SetBasicAuth(url.QueryEscape(id), url.QueryEscape(secret))
	}
	w := httptest.NewRecorder()
	s.Token(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (s *Service) swap(id, secret, token, to string) (int, map[string]any) {
	return s.ask(id, secret, "grant_type", grantExchange, "subject_token", token, "subject_token_type", typeAccess, "resource", to)
}

func TestAgents(t *testing.T) {
	t.Parallel()
	s := setup(t, &OIDC{Issuer: "https://sso.example.com", ClientID: "gateway", Audience: "mcp"})
	ctx := t.Context()
	root, alice, bob := s.mustUser(t, "root", Admin), s.mustUser(t, "alice"), s.mustUser(t, "bob")
	secret := s.register(t, AgentInput{ID: " Support ", Title: "@客服助手", Owners: []string{"Alice"}, Audiences: []string{"app-1", " ", "app-1"}})
	if !strings.HasPrefix(secret, secretPrefix) {
		t.Fatalf("没有给密钥：%q", secret)
	}
	for name, c := range map[string]struct {
		in   AgentInput
		want int
	}{
		"重名":                 {AgentInput{ID: "support"}, 409},
		"没有名称":               {AgentInput{}, 400},
		"名称里有斜杠":             {AgentInput{ID: "a/b"}, 400},
		"会和 MCP Server 的地址混": {AgentInput{ID: "mcp"}, 400},
		"客户端 ID 被别人用了":       {AgentInput{ID: "other", Audiences: []string{"app-1"}}, 409},
		"填成了网关自己的客户端 ID":     {AgentInput{ID: "other", Audiences: []string{"gateway"}}, 400},
		"填成了网关自己的受众":         {AgentInput{ID: "other", Audiences: []string{"mcp"}}, 400},
		"签发方不是 https":        {AgentInput{ID: "other", Issuer: "http://sso.example.com", Subject: "x"}, 400},
		"有签发方却没写身份":          {AgentInput{ID: "other", Issuer: "https://k8s.example.com"}, 400},
		"有身份却没写签发方":          {AgentInput{ID: "other", Subject: "x"}, 400},
		"回调地址不安全":            {AgentInput{ID: "other", RedirectURIs: []string{"http://a.example.com/cb"}}, 400},
	} {
		if _, err := s.SaveAgent(ctx, "root", true, c.in); status(err) != c.want {
			t.Errorf("%s：应该是 %d，得到 %v", name, c.want, err)
		}
	}
	list, err := s.Agents(ctx)
	if err != nil || len(list) != 1 || list[0].ID != "support" || list[0].Title != "客服助手" || !list[0].HasSecret || !slices.Equal(list[0].Owners, []string{"alice"}) || !slices.Equal(list[0].Audiences, []string{"app-1"}) {
		t.Fatalf("%+v %v", list, err)
	}

	own := func(secret string) int {
		code, _ := s.ask("support", secret, "grant_type", "client_credentials", "resource", base+"/orders/mcp")
		return code
	}
	if own(secret) != 200 || own("wrong") != 401 || own("") != 401 {
		t.Error("要核对密钥")
	}
	if code, out := s.ask("", "", "grant_type", "client_credentials", "client_id", "support", "resource", base+"/orders/mcp"); code != 401 || out["error"] != "invalid_client" {
		t.Errorf("注册过的不出示密钥不行：%d %v", code, out)
	}
	if _, err := s.RotateSecret(ctx, bob, "support"); status(err) != 403 {
		t.Errorf("不是负责人不能换密钥：%v", err)
	}
	next, err := s.RotateSecret(ctx, alice, "support")
	if err != nil || own(next) != 200 || own(secret) != 200 {
		t.Errorf("换了密钥，旧的还要能用一天：%v", err)
	}
	if _, err := s.db.Exec(ctx, `update agents set old_until = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if own(secret) != 401 || own(next) != 200 {
		t.Error("过了一天，旧密钥不能再用")
	}
	if again, err := s.SaveAgent(ctx, "root", false, AgentInput{ID: "support", Title: "客服"}); err != nil || again != "" || own(next) != 200 {
		t.Errorf("只改名称，密钥不变：%q %v", again, err)
	}
	if _, err := s.SaveAgent(ctx, "root", false, AgentInput{ID: "support", Issuer: "https://k8s.example.com", Subject: "system:serviceaccount:a:b"}); err != nil || own(next) != 401 {
		t.Errorf("改用身份令牌之后，密钥不能再用：%v", err)
	}
	if _, err := s.RotateSecret(ctx, root, "support"); status(err) != 400 {
		t.Errorf("没有密钥可换：%v", err)
	}
	if again, err := s.SaveAgent(ctx, "root", false, AgentInput{ID: "support", Disabled: true}); err != nil || own(again) != 401 {
		t.Errorf("停用了就不能再用：%v", err)
	}
	if _, err := s.SaveAgent(ctx, "root", false, AgentInput{ID: "nope"}); status(err) != 404 {
		t.Errorf("没有这个智能体：%v", err)
	}

	rule, err := s.AddPolicy(ctx, "root", Policy{Subject: "agent", Agent: "@support", Access: "all", Effect: "allow"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAgent(ctx, "root", "support"); status(err) != 409 {
		t.Errorf("规则还在，以后重名的会白得权限：%v", err)
	}
	if err := s.DeletePolicy(ctx, "root", rule); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAgent(ctx, "root", "support"); err != nil {
		t.Error(err)
	}
	if err := s.DeleteAgent(ctx, "root", "support"); status(err) != 404 {
		t.Errorf("删第二次应该说没有：%v", err)
	}
}

// TestHandoff 用户登录甲，甲交给乙，乙调用工具。每一步的令牌只能用在下一步。
func TestHandoff(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	ctx := t.Context()
	admin, alice := s.mustUser(t, "root", Admin), s.mustUser(t, "alice", "sales")
	first := s.register(t, AgentInput{ID: "planner", RedirectURIs: []string{"https://planner.example.com/cb"}})
	second := s.register(t, AgentInput{ID: "support"})
	s.register(t, AgentInput{ID: "third"})
	orders, support := base+"/orders/mcp", gateway.AgentURL(base, "support")

	// 用户在网关登录，授权给甲。
	a, back, err := s.ParseAuth(ctx, alice, url.Values{"client_id": {"planner"}, "response_type": {"code"}, "code_challenge": {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, "code_challenge_method": {"S256"}})
	if err != nil || back != "" || !a.All() || !a.Registered || a.Resource != gateway.AgentURL(base, "planner") {
		t.Fatalf("%+v %q %v", a, back, err)
	}
	if _, back, _ := s.ParseAuth(ctx, alice, url.Values{"client_id": {"planner"}, "response_type": {"code"}, "code_challenge": {a.Challenge}, "code_challenge_method": {"S256"}, "resource": {support}}); !strings.Contains(back, "invalid_target") {
		t.Errorf("不能要写给别的智能体的令牌：%q", back)
	}
	to, err := s.Grant(alice, a)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(to)
	form := []string{"grant_type", "authorization_code", "code", u.Query().Get("code"), "code_verifier", "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"}
	if code, out := s.ask("", "", append(form, "client_id", "planner")...); code != 401 {
		t.Errorf("注册过的换令牌时也要出示密钥：%d %v", code, out)
	}
	code, tok := s.ask("planner", first, form...)
	if code != 200 {
		t.Fatalf("%d %v", code, tok)
	}
	login := tok["access_token"].(string)
	if _, _, err := s.Verify(ctx, login, orders); err == nil {
		t.Error("写给甲的令牌不能直接用来调用工具")
	}

	// 甲交给乙，乙再去调用工具。
	code, tok = s.swap("planner", first, login, support)
	if code != 200 || tok["issued_token_type"] != typeAccess || tok["token_type"] != "Bearer" || tok["expires_in"].(float64) < 3000 {
		t.Fatalf("%d %v", code, tok)
	}
	handed := tok["access_token"].(string)
	if _, _, err := s.Verify(ctx, handed, orders); err == nil {
		t.Error("交给乙的令牌不能直接用来调用工具")
	}
	code, tok = s.swap("support", second, handed, orders)
	if code != 200 || tok["expires_in"].(float64) > callTTL.Seconds() {
		t.Fatalf("%d %v", code, tok)
	}
	call := tok["access_token"].(string)
	c, expires, err := s.Verify(ctx, call, orders)
	if err != nil || c.ID != alice.ID || c.User != "alice" || c.Agent != "@support" || !slices.Equal(c.Via, []string{"@planner"}) || !slices.Equal(c.Roles, []string{"sales"}) || time.Until(expires) > callTTL {
		t.Fatalf("%+v %v %v", c, expires, err)
	}
	if act, _ := json.Marshal(c.Actor()); string(act) != `{"sub":"@support","act":{"sub":"@planner"}}` {
		t.Errorf("%s", act)
	}

	for name, c := range map[string]struct {
		id, secret, token, to, want string
	}{
		"捡到写给甲的令牌":        {"support", second, login, orders, "invalid_grant"},
		"捡到写给乙的令牌":        {"planner", first, handed, orders, "invalid_grant"},
		"拿调用工具的令牌来换":      {"support", second, call, support, "invalid_grant"},
		"令牌是编的":           {"support", second, "mgw_AAAA", orders, "invalid_grant"},
		"令牌被改过":           {"support", second, handed[:len(handed)-8] + "AAAAAAAA", orders, "invalid_grant"},
		"没有这个 MCP Server": {"support", second, handed, base + "/nope/mcp", "invalid_target"},
		"没有这个智能体":         {"support", second, handed, gateway.AgentURL(base, "nope"), "invalid_target"},
		"要去别的网站":          {"support", second, handed, "https://other.example.com/orders/mcp", "invalid_target"},
		"密钥不对":            {"support", first, handed, orders, "invalid_client"},
		"没注册过的不能换":        {"", "", handed, orders, "invalid_client"},
	} {
		if code, out := s.swap(c.id, c.secret, c.token, c.to); code < 400 || out["error"] != c.want {
			t.Errorf("%s：%d %v", name, code, out)
		}
	}
	for name, form := range map[string][]string{
		"写了 actor_token": {"actor_token", "x", "subject_token_type", typeAccess},
		"没写令牌类型":         {},
		"要别的类型":          {"subject_token_type", typeAccess, "requested_token_type", "urn:ietf:params:oauth:token-type:saml2"},
	} {
		if code, out := s.ask("support", second, append(form, "grant_type", grantExchange, "subject_token", handed, "resource", orders)...); code != 400 || out["error"] != "invalid_request" {
			t.Errorf("%s：%d %v", name, code, out)
		}
	}

	// 令牌快到期时换出来的，也不能更久。
	short, err := s.keys.Sign(gateway.AccessToken, support, "alice", 20*time.Second, map[string]any{"act": map[string]any{"sub": "@planner"}})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := s.swap("support", second, short, orders); code != 200 || out["expires_in"].(float64) > 20 {
		t.Errorf("不能比上一步的活得久：%d %v", code, out)
	}
	// 转来转去停不下来的，要拦住。
	token := handed
	for i := range maxChain + 1 {
		code, out := s.swap("support", second, token, support)
		if code != 200 {
			if i != maxChain-1 || !strings.Contains(out["error_description"].(string), "超过") {
				t.Errorf("第%d次：%d %v", i, code, out)
			}
			break
		}
		if token = out["access_token"].(string); i == maxChain {
			t.Error("绕了这么多圈还没拦住")
		}
	}

	if code, _ := s.swap("support", second, handed, gateway.AgentURL(base, "third")); code != 200 {
		t.Errorf("还能再交给下一个：%d", code)
	}
	if _, err := s.SaveAgent(ctx, "root", false, AgentInput{ID: "third", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	if code, out := s.swap("support", second, handed, gateway.AgentURL(base, "third")); code != 400 || out["error"] != "invalid_target" {
		t.Errorf("不能交给停用的智能体：%d %v", code, out)
	}

	// 中间有谁停用了，整条链都不能用。
	if _, err := s.SaveAgent(ctx, "root", false, AgentInput{ID: "planner", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	s.Forget()
	if _, _, err := s.Verify(ctx, call, orders); err == nil {
		t.Error("经过了停用的智能体，不能再用")
	}
	if _, err := s.stored(ctx, login); err == nil {
		t.Error("停用之后，用户给它的授权也不能用")
	}
	if _, err := s.SaveAgent(ctx, "root", false, AgentInput{ID: "planner"}); err != nil {
		t.Fatal(err)
	}
	s.Forget()
	if _, _, err := s.Verify(ctx, call, orders); err != nil {
		t.Errorf("恢复之后又能用：%v", err)
	}
	if err := s.Update(ctx, admin, alice.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	s.Forget()
	if _, _, err := s.Verify(ctx, call, orders); err == nil {
		t.Error("用户停用了，替他办事的令牌也不能再用")
	}
	if code, _ := s.swap("support", second, handed, orders); code != 400 {
		t.Error("用户停用了，不能再换令牌")
	}
}

// TestAlone 智能体以机器身份调用，没有用户。
func TestAlone(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	ctx := t.Context()
	secret := s.register(t, AgentInput{ID: "night"})
	other := s.register(t, AgentInput{ID: "helper"})
	own := func(to string) string {
		t.Helper()
		code, out := s.ask("night", secret, "grant_type", "client_credentials", "resource", to)
		if code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		return out["access_token"].(string)
	}
	c, _, err := s.Verify(ctx, own(base+"/orders/mcp"), base+"/orders/mcp")
	if err != nil || c.ID != 0 || c.User != "@night" || c.Agent != "@night" || len(c.Via) != 0 || !c.Alone() {
		t.Fatalf("%+v %v", c, err)
	}
	if code, out := s.ask("", "", "grant_type", "client_credentials", "client_id", "c_1", "resource", base+"/orders/mcp"); code != 401 || out["error"] != "invalid_client" {
		t.Errorf("没注册过的不能独立运行：%d %v", code, out)
	}
	code, out := s.swap("helper", other, own(gateway.AgentURL(base, "helper")), base+"/orders/mcp")
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if c, _, err := s.Verify(ctx, out["access_token"].(string), base+"/orders/mcp"); err != nil || c.User != "@night" || c.Agent != "@helper" || !slices.Equal(c.Via, []string{"@night"}) {
		t.Errorf("%+v %v", c, err)
	}
	forged, err := s.keys.Sign(gateway.AccessToken, base+"/orders/mcp", "@night", time.Minute, map[string]any{"act": map[string]any{"sub": "@helper"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Verify(ctx, forged, base+"/orders/mcp"); err == nil {
		t.Error("独立运行的智能体自己必须在链里")
	}
	for name, claims := range map[string]map[string]any{"没有智能体": {}, "智能体不存在": {"act": map[string]any{"sub": "@nope"}}} {
		token, _ := s.keys.Sign(gateway.AccessToken, base+"/orders/mcp", "@night", time.Minute, claims)
		if _, _, err := s.Verify(ctx, token, base+"/orders/mcp"); err == nil {
			t.Errorf("%s：应该拒绝", name)
		}
	}
	backend, _ := s.keys.Sign("JWT", base+"/orders/mcp", "@night", time.Minute, map[string]any{"act": map[string]any{"sub": "@night"}})
	if _, _, err := s.Verify(ctx, backend, base+"/orders/mcp"); err == nil {
		t.Error("签给服务的令牌不能拿来调用工具")
	}
}

// TestWorkload 智能体不用密钥，靠运行环境签发的令牌证明身份。
func TestWorkload(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	k8s, stranger := fakeidp.New(t), fakeidp.New(t)
	s.register(t, AgentInput{ID: "support", Issuer: k8s.URL, Subject: "system:serviceaccount:cs:support"})
	ask := func(kind, token string, more ...string) (int, map[string]any) {
		return s.ask("", "", append(more, "grant_type", "client_credentials", "resource", base+"/orders/mcp", "client_assertion_type", kind, "client_assertion", token)...)
	}
	good := map[string]any{"sub": "system:serviceaccount:cs:support", "aud": base}
	for _, kind := range []string{assertJWT, assertSPIFFE} {
		if code, out := ask(kind, k8s.Sign(t, good)); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
	}
	if code, _ := ask(assertJWT, k8s.Sign(t, good), "client_id", "support"); code != 200 {
		t.Error("写了名称也可以")
	}
	for name, c := range map[string]struct{ kind, token, client string }{
		"写给别人的":     {assertJWT, k8s.Sign(t, map[string]any{"sub": good["sub"], "aud": "https://other.example.com"}), ""},
		"别的服务账号":    {assertJWT, k8s.Sign(t, map[string]any{"sub": "system:serviceaccount:cs:other", "aud": base}), ""},
		"过期了":       {assertJWT, k8s.Sign(t, map[string]any{"sub": good["sub"], "aud": base, "exp": time.Now().Add(-time.Hour).Unix()}), ""},
		"没注册过的签发方":  {assertJWT, stranger.Sign(t, good), ""},
		"冒充注册过的签发方": {assertJWT, stranger.Sign(t, map[string]any{"iss": k8s.URL, "sub": good["sub"], "aud": base}), ""},
		"名称对不上":     {assertJWT, k8s.Sign(t, good), "other"},
		"不是令牌":      {assertJWT, "abc", ""},
		"类型不对":      {"x", k8s.Sign(t, good), ""},
	} {
		more := []string{}
		if c.client != "" {
			more = []string{"client_id", c.client}
		}
		if code, out := ask(c.kind, c.token, more...); code != 401 && !(name == "类型不对" && code == 400) {
			t.Errorf("%s：%d %v", name, code, out)
		}
	}
	_, out := ask(assertJWT, k8s.Sign(t, good))
	call, _ := out["access_token"].(string)
	if _, _, err := s.Verify(t.Context(), call, base+"/orders/mcp"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveAgent(t.Context(), "root", false, AgentInput{ID: "support", Issuer: k8s.URL, Subject: good["sub"].(string), Disabled: true}); err != nil {
		t.Fatal(err)
	}
	if code, _ := ask(assertJWT, k8s.Sign(t, good)); code != 401 {
		t.Errorf("停用之后不能再换令牌：%d", code)
	}
	if err := s.DeleteAgent(t.Context(), "root", "support"); err != nil {
		t.Fatal(err)
	}
	s.Forget()
	if _, _, err := s.Verify(t.Context(), call, base+"/orders/mcp"); err == nil {
		t.Error("删掉之后，以前换的令牌也不能再用")
	}
	s.register(t, AgentInput{ID: "support", Issuer: k8s.URL, Subject: good["sub"].(string)})
	k8s.Close()
	s.issuers.Clear()
	if code, out := ask(assertJWT, k8s.Sign(t, good)); code != 503 || out["error"] != "temporarily_unavailable" {
		t.Errorf("找不到签发方，不能说成是智能体的错：%d %v", code, out)
	}
}

// TestCompanyHandoff 用户用公司账号登录智能体，智能体拿着公司的令牌来换。
func TestCompanyHandoff(t *testing.T) {
	t.Parallel()
	idp := fakeidp.New(t)
	s := setup(t, &OIDC{Issuer: idp.URL, ClientID: "gateway", HTTP: http.DefaultClient})
	ctx := t.Context()
	secret := s.register(t, AgentInput{ID: "support", Audiences: []string{"app-support"}})
	s.register(t, AgentInput{ID: "planner", Audiences: []string{"app-planner"}})
	alice := func(more map[string]any) string {
		all := map[string]any{"sub": "7", "email": "alice@example.com", "aud": "app-support"}
		for k, v := range more {
			all[k] = v
		}
		return idp.Sign(t, all)
	}
	for name, c := range map[string]struct {
		claims map[string]any
		want   []string
	}{
		"自己登录拿到的":     {map[string]any{"azp": "app-support"}, nil},
		"什么都没写":       {nil, nil},
		"公司的网页替他拿的":   {map[string]any{"azp": "portal"}, nil},
		"注册过的智能体替他拿的": {map[string]any{"azp": "app-planner"}, []string{"@planner"}},
		"公司已经换过几手":    {map[string]any{"act": map[string]any{"sub": "app-planner", "act": map[string]any{"sub": "@front"}}}, []string{"front", "@planner"}},
	} {
		code, out := s.swap("support", secret, alice(c.claims), base+"/orders/mcp")
		if code != 200 {
			t.Errorf("%s：%d %v", name, code, out)
			continue
		}
		got, _, err := s.Verify(ctx, out["access_token"].(string), base+"/orders/mcp")
		if err != nil || got.User != "alice@example.com" || got.Agent != "@support" || !slices.Equal(got.Via, c.want) {
			t.Errorf("%s：%+v %v", name, got, err)
		}
	}
	for name, aud := range map[string]string{"写给别的应用的": "app-planner", "写给网关的": "gateway"} {
		if code, out := s.swap("support", secret, alice(map[string]any{"aud": aud}), base+"/orders/mcp"); code != 400 || out["error"] != "invalid_grant" {
			t.Errorf("%s：%d %v", name, code, out)
		}
	}

	// 直接拿公司的令牌来调用工具时，也认得出注册过的智能体。
	direct := func(claims map[string]any) (gateway.Caller, error) {
		claims["aud"] = base + "/orders/mcp"
		c, _, err := s.Verify(ctx, alice(claims), base+"/orders/mcp")
		return c, err
	}
	if c, err := direct(map[string]any{"azp": "app-planner"}); err != nil || c.Agent != "@planner" || len(c.Via) != 0 {
		t.Errorf("%+v %v", c, err)
	}
	if c, err := direct(map[string]any{"azp": "@planner"}); err != nil || c.Agent != "planner" {
		t.Errorf("公司那边恰好叫 @planner 的，不能当成注册过的：%+v %v", c, err)
	}
	if c, err := direct(map[string]any{"act": map[string]any{"sub": "app-support", "act": map[string]any{"sub": "app-planner"}}}); err != nil || c.Agent != "@support" || !slices.Equal(c.Via, []string{"@planner"}) {
		t.Errorf("%+v %v", c, err)
	}
	if _, err := s.SaveAgent(ctx, "root", false, AgentInput{ID: "planner", Audiences: []string{"app-planner"}, Disabled: true}); err != nil {
		t.Fatal(err)
	}
	s.Forget()
	if _, err := direct(map[string]any{"azp": "app-planner"}); err == nil {
		t.Error("停用的智能体拿公司的令牌来也不行")
	}
}

// TestNoImpersonation 自己起名的客户端冒充不了注册过的智能体。
func TestNoImpersonation(t *testing.T) {
	t.Parallel()
	s := setup(t, nil)
	ctx := t.Context()
	u := s.mustUser(t, "alice")
	for _, name := range []string{"@support", " @@support", "＠support", "\u200b@support"} {
		token, err := s.CreateToken(ctx, u, name, nil, 1)
		if err != nil {
			t.Fatal(err)
		}
		if c, _, err := s.Verify(ctx, token, base+"/orders/mcp"); err != nil || c.Agent != "support" {
			t.Errorf("%q：%+v %v", name, c, err)
		}
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"redirect_uris":["http://127.0.0.1/cb"],"client_name":"`+name+`"}`))
		w := httptest.NewRecorder()
		s.Register(w, r)
		var out map[string]any
		if json.Unmarshal(w.Body.Bytes(), &out); out["client_name"] != "support" {
			t.Errorf("%q：%v", name, out)
		}
	}
}
