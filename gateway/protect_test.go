package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func last(e env) Event { return (*e.events)[len(*e.events)-1] }

func TestRateLimit(t *testing.T) {
	e := start(t, func(c *Config) { c.Allow = anyone },
		pub("slow", func(p *Published) { p.RatePerMin = 3 }), pub("other", nil))
	for i := range 3 {
		if r := e.call(t, "alice", "slow", `{"id":"1"}`); r.Result.IsError {
			t.Fatalf("第 %d 次不该被限：%s", i+1, r.text())
		}
	}
	if r := e.call(t, "alice", "slow", `{"id":"1"}`); !r.Result.IsError || !strings.Contains(r.text(), "已触发限流") || last(e).Outcome != "limited" {
		t.Errorf("第 4 次应该被限：%s %+v", r.text(), last(e))
	}
	if a, b := e.call(t, "bob", "slow", `{"id":"1"}`), e.call(t, "alice", "other", `{"id":"1"}`); a.Result.IsError || b.Result.IsError {
		t.Error("限的只是这个人的这个工具，不该影响别人和别的工具")
	}
	if e.fake.count() != 5 {
		t.Errorf("被限的不该到后端，后端收到 %d 次", e.fake.count())
	}
}

func TestBreaker(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	e := start(t, func(c *Config) { c.BreakAfter, c.BreakFor = 3, 80*time.Millisecond }, pub("get", nil),
		pub("write", func(p *Published) { p.Write, p.Confirm, p.Key = true, ConfirmClient, "w" }), pub("other", func(p *Published) { p.Key = "o" }))
	e.fake.result = func(Call) (Result, error) {
		if down.Load() {
			return Result{}, errors.New("连不上")
		}
		return Result{JSON: json.RawMessage(`{}`)}, nil
	}
	call := func(name string) reply { return e.call(t, "alice", name, `{"id":"1"}`) }
	for range 3 {
		call("get")
	}
	if r := call("get"); !strings.Contains(r.text(), "未执行") || last(e).Outcome != "broken" || e.fake.count() != 3 {
		t.Fatalf("连续 3 次故障后应该暂停：%s，后端收到 %d 次", r.text(), e.fake.count())
	}
	if p := e.Paused(); len(p) != 1 {
		t.Errorf("应该报出暂停的工具：%v", p)
	}
	call("other")
	if last(e).Outcome != "failed" {
		t.Error("一个工具熔断，不该影响同一个后端的其他工具")
	}
	time.Sleep(90 * time.Millisecond)
	if call("get"); last(e).Outcome != "failed" || e.fake.count() != 5 {
		t.Errorf("到时间应该放一个去试：%+v", last(e))
	}
	if call("get"); last(e).Outcome != "broken" {
		t.Errorf("试了还不行，应该接着暂停：%+v", last(e))
	}
	down.Store(false)
	time.Sleep(90 * time.Millisecond)
	if r := call("get"); r.Result.IsError {
		t.Errorf("后端好了应该恢复：%s", r.text())
	}
	if len(e.Paused()) != 0 {
		t.Error("恢复后不该还显示暂停")
	}

	// 暂停期间不打扰用户，也不能把他刚给的确认用掉。
	state := call("write").Result.RequestState
	down.Store(true)
	for range 3 {
		s := call("write").Result.RequestState
		e.call(t, "alice", "write", `{"id":"1"}`, accept(s, "accept"))
	}
	if r := call("write"); len(r.Result.InputRequests) != 0 || last(e).Outcome != "broken" {
		t.Errorf("后端坏着，不该让用户确认：%+v", r)
	}
	e.call(t, "alice", "write", `{"id":"1"}`, accept(state, "accept"))
	down.Store(false)
	time.Sleep(90 * time.Millisecond)
	if r := e.call(t, "alice", "write", `{"id":"1"}`, accept(state, "accept")); r.Result.IsError {
		t.Errorf("暂停时没用掉的确认，恢复后应该还能用：%s", r.text())
	}
}

// TestBreaksWhileConfirming 用户还在看确认页的时候后端坏了，他同意之后也不能再去调。
func TestBreaksWhileConfirming(t *testing.T) {
	var e env
	e = start(t, func(c *Config) {
		c.BreakAfter = 1
		c.Approve = func(context.Context, Approval) (string, error) {
			e.breaker.leave(e.current.Load().tool("orders", "pay").circuit(), faulty)
			return "", nil
		}
	}, pub("pay", func(p *Published) { p.Write, p.Confirm = true, ConfirmPage }))
	if r := e.call(t, "alice", "pay", `{"id":"1"}`); !strings.Contains(r.text(), "未执行") || last(e).Outcome != "broken" || e.fake.count() != 0 {
		t.Errorf("%s %+v，后端收到 %d 次", r.text(), last(e), e.fake.count())
	}
}

// TestCancelIsNotAFault 客户端中途走了，不能怪后端；后端自己不行才算。
func TestCancelIsNotAFault(t *testing.T) {
	e := start(t, func(c *Config) { c.BreakAfter = 2 }, pub("get", nil))
	e.fake.result = func(Call) (Result, error) { return Result{}, context.Canceled }
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for _, c := range []struct {
		ctx    context.Context
		paused int
	}{{gone, 0}, {t.Context(), 1}} {
		for range 3 {
			e.invoke(c.ctx, "orders", e.current.Load().tool("orders", "get"), Call{}, Credential{})
		}
		if p := e.Paused(); len(p) != c.paused {
			t.Errorf("应有 %d 个暂停，得到 %v", c.paused, p)
		}
	}
}

func TestBreakerIgnoresCancel(t *testing.T) {
	b := breaker{after: 2, wait: time.Millisecond}
	b.leave("k", faulty)
	b.leave("k", unknown)
	if b.open("k") {
		t.Error("客户端取消不算故障")
	}
	b.leave("k", faulty)
	time.Sleep(2 * time.Millisecond)
	if !b.enter("k") || b.enter("k") {
		t.Error("同一时间只放一个去试")
	}
	b.leave("k", unknown)
	if !b.enter("k") {
		t.Error("去试的那个被取消了，应该再放一个")
	}
}

func TestRejectedCredential(t *testing.T) {
	var mu sync.Mutex
	token, dropped := "old", 0
	e := start(t, func(c *Config) {
		c.Credentials = func(context.Context, Caller, string, Tool) (Credential, error) {
			mu.Lock()
			defer mu.Unlock()
			if token == "" {
				return Credential{}, &NeedsLogin{URL: "https://gw/connect/x"}
			}
			return Credential{Header: http.Header{"Authorization": {token}}}, nil
		}
		c.Rejected = func(_ context.Context, _ Caller, _ Tool, used Credential) bool {
			mu.Lock()
			defer mu.Unlock()
			dropped++
			token = map[string]string{"old": "new"}[used.Header.Get("Authorization")]
			return true
		}
	}, pub("write", func(p *Published) { p.Write = true }))
	good := "new"
	e.fake.result = func(c Call) (Result, error) {
		if c.Header.Get("Authorization") != good {
			return Result{}, fmt.Errorf("后端返回 401：%w", ErrUnauthorized)
		}
		return Result{JSON: json.RawMessage(`{"done":true}`)}, nil
	}
	if r := e.call(t, "alice", "write", `{"id":"1"}`); r.Result.IsError || dropped != 1 {
		t.Fatalf("旧令牌失效，应该换新的重试：%s（作废 %d 次）", r.text(), dropped)
	}
	good = "别的"
	r := e.call(t, "alice", "write", `{"id":"1"}`)
	if r.Result.InputRequests["login"].Params["url"] != "https://gw/connect/x" {
		t.Errorf("换不到新的，应该请用户重新授权：%+v", r)
	}
	if last(e).Outcome != "asked" || len(e.Paused()) != 0 {
		t.Errorf("凭证问题不是后端故障：%+v", last(e))
	}
}

// approvals 模拟控制面里的确认表。
type approvals struct {
	mu   sync.Mutex
	rows map[string]string // 摘要 → pending、approved、declined
	seen []Approval
}

func (a *approvals) approve(_ context.Context, r Approval) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := fmt.Sprint(r.Caller.User, r.Server, r.Tool, r.Digest)
	a.seen = append(a.seen, r)
	switch a.rows[key] {
	case "approved":
		delete(a.rows, key)
		return "", nil
	case "declined":
		delete(a.rows, key)
		return "", ErrDeclined
	}
	a.rows[key] = "pending"
	return "https://gw/confirm/1", nil
}

func (a *approvals) decide(status string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.rows {
		a.rows[k] = status
	}
}

func TestPageConfirm(t *testing.T) {
	a := &approvals{rows: map[string]string{}}
	e := start(t, func(c *Config) { c.Approve, c.UserWait = a.approve, 1200*time.Millisecond },
		pub("pay", func(p *Published) { p.Write, p.Confirm = true, ConfirmPage }))
	const args = `{"id":"1","amount":5}`
	answer := func(action string) map[string]any {
		return map[string]any{"inputResponses": map[string]any{"confirm": map[string]any{"action": action}}}
	}
	r := e.call(t, "alice", "pay", args)
	if q := r.Result.InputRequests["confirm"]; q.Params["mode"] != "url" || q.Params["url"] != "https://gw/confirm/1" || e.fake.count() != 0 {
		t.Fatalf("应该请用户打开确认页：%+v", r)
	}
	if got := string(a.seen[0].Args); strings.Contains(got, "acme") || !strings.Contains(got, `"amount":5`) {
		t.Errorf("确认页上应有参数、没有固定参数：%s", got)
	}
	if r := e.call(t, "alice", "pay", args, answer("accept")); len(r.Result.InputRequests) == 0 || e.fake.count() != 0 {
		t.Fatalf("客户端说同意不算数，要网页上同意才行：%+v", r)
	}
	time.AfterFunc(300*time.Millisecond, func() { a.decide("approved") })
	if r := e.call(t, "alice", "pay", args, answer("accept")); r.Result.IsError || e.fake.count() != 1 {
		t.Fatalf("网页上同意后应该自动继续：%s", r.text())
	}
	if r := e.call(t, "alice", "pay", args); len(r.Result.InputRequests) == 0 || e.fake.count() != 1 {
		t.Errorf("一次同意只能执行一次：%+v", r)
	}
	a.decide("approved")
	if e.call(t, "alice", "pay", `{"id":"1","amount":500}`); e.fake.count() != 1 {
		t.Error("同意的是 5，不能拿去执行 500")
	}
	a.decide("declined")
	if r := e.call(t, "alice", "pay", args, answer("accept")); !r.Result.IsError || last(e).Outcome != "declined" {
		t.Errorf("网页上拒绝了：%+v", r)
	}
	if r := e.call(t, "alice", "pay", args, answer("decline")); !r.Result.IsError || last(e).Outcome != "declined" {
		t.Errorf("客户端里就拒绝了：%+v", r)
	}
}

// TestConfirmForOldClients 旧客户端不会弹窗，要能退回到网页确认。
func TestConfirmForOldClients(t *testing.T) {
	a := &approvals{rows: map[string]string{}}
	for _, mode := range []string{ConfirmClient, ConfirmPage} {
		e := start(t, func(c *Config) { c.Approve = a.approve }, pub("pay", func(p *Published) { p.Write, p.Confirm = true, mode }))
		cs := e.connect(t, "2025-11-25", nil)
		pay := func() *mcp.CallToolResult {
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "pay", Arguments: map[string]any{"id": "1"}})
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		if res := pay(); !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "https://gw/confirm/1") || e.fake.count() != 0 {
			t.Fatalf("%s：应该把确认页地址写在文字里：%+v", mode, res)
		}
		a.decide("approved")
		if res := pay(); res.IsError || e.fake.count() != 1 {
			t.Errorf("%s：同意之后再调一次就该执行：%+v", mode, res)
		}
	}
}

func TestOnceFailureBlocks(t *testing.T) {
	e := start(t, func(c *Config) {
		c.Once = func(context.Context, string, time.Duration) (bool, error) {
			return false, errors.New("数据库连不上")
		}
	}, pub("refund", func(p *Published) { p.Write, p.Confirm = true, ConfirmClient }))
	state := e.call(t, "alice", "refund", `{"id":"1"}`).Result.RequestState
	if r := e.call(t, "alice", "refund", `{"id":"1"}`, accept(state, "accept")); !r.Result.IsError || e.fake.count() != 0 || last(e).Outcome != "failed" {
		t.Errorf("核对不了就不能执行：%+v %+v", r, last(e))
	}
}

func TestMaskRules(t *testing.T) {
	all := Mask{Types: MaskTypes, Fields: []string{"password", "api_key"}}.compile()
	base := DefaultMask()
	normal := base.compile()
	for _, c := range []struct {
		name     string
		m        *masker
		in, want string
	}{
		{"身份证", normal, `{"id":"11010519491231002X"}`, `{"id":"****002X"}`},
		{"句子里的身份证", normal, `{"note":"证件11010519491231002X，已核验"}`, `{"note":"证件****002X，已核验"}`},
		{"校验位不对的不是身份证", normal, `{"id":"110105194912310021"}`, ``},
		{"18 位订单号", normal, `{"order":"202612221234567890"}`, ``},
		{"银行卡", normal, `{"c":"6222021234567890128"}`, `{"c":"****0128"}`},
		{"分段的银行卡", normal, `{"c":"卡 4111 1111 1111 1111 到期"}`, `{"c":"卡 ****1111 到期"}`},
		{"数字形式的银行卡", normal, `{"c":4111111111111111}`, `{"c":"****1111"}`},
		{"两张卡", normal, `{"c":"4111111111111111 5500000000000004"}`, `{"c":"****1111 ****0004"}`},
		{"过不了校验位的长数字", normal, `{"c":"4111111111111112"}`, ``},
		{"长编号里的一段", normal, `{"c":"A4111111111111111"}`, ``},
		{"雪花 ID 不丢精度", normal, `{"id":1945678901234567890}`, ``},
		{"默认不动手机号", normal, `{"p":"13812345678"}`, ``},
		{"手机号", all, `{"p":"13812345678 13987654321"}`, `{"p":"138****5678 139****4321"}`},
		{"带区号的手机号", all, `{"p":"+86 138-1234-5678"}`, `{"p":"+138****5678"}`},
		{"邮箱", all, `{"e":"联系 zhang.san@example.com 吧"}`, `{"e":"联系 z***@example.com 吧"}`},
		{"字段名", normal, `{"Pass-Word":"x","clientSecret":{"a":1},"access_token":null}`, `{"Pass-Word":"[已脱敏]","access_token":null,"clientSecret":"[已脱敏]"}`},
		{"翻页标记不是密码", normal, `{"next_page_token":"abc"}`, ``},
		{"GitHub 令牌", normal, `{"t":"ghp_` + strings.Repeat("a", 36) + `"}`, `{"t":"[已脱敏]"}`},
		{"JWT", normal, `["eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc-_def"]`, `["[已脱敏]"]`},
		{"连接串里的密码", normal, `["postgres://app:s3cret@db:5432/x"]`, `["postgres://app:[已脱敏]@db:5432/x"]`},
		{"没有要盖的就不动顺序", normal, `{"b":1,"a":2}`, ``},
	} {
		want := c.want
		if want == "" {
			want = c.in
		}
		if got := string(c.m.raw(json.RawMessage(c.in))); got != want {
			t.Errorf("%s：得到 %s，应为 %s", c.name, got, want)
		}
	}
	key := "-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----\n后面"
	if got := normal.text(key); got != "[已脱敏]\n后面" {
		t.Errorf("私钥：%q", got)
	}
	if got := normal.text(` {"password":"x"} `); got != `{"password":"[已脱敏]"}` {
		t.Errorf("文字里的 JSON：%s", got)
	}
}

func TestMaskInCalls(t *testing.T) {
	custom := &Mask{Fields: []string{"salary"}}
	e := start(t, nil, pub("read", nil), pub("hr", func(p *Published) { p.Mask = custom }))
	body := json.RawMessage(`{"name":"张三","salary":100,"card":"4111111111111111"}`)
	e.fake.result = func(Call) (Result, error) { return Result{JSON: body}, nil }
	if r := e.call(t, "alice", "read", `{"id":"1"}`); r.text() != `{"card":"****1111","name":"张三","salary":100}` || r.Result.Structured["card"] != "****1111" {
		t.Errorf("默认规则：%s %v", r.text(), r.Result.Structured)
	}
	if r := e.call(t, "alice", "hr", `{"id":"1"}`); r.text() != `{"card":"4111111111111111","name":"张三","salary":"[已脱敏]"}` {
		t.Errorf("单独设的规则：%s", r.text())
	}
	e.fake.result = func(Call) (Result, error) { return Result{JSON: body, IsError: true}, nil }
	if r := e.call(t, "alice", "read", `{"id":"1"}`); strings.Contains(r.text(), "4111111111111111") {
		t.Errorf("报错内容也要盖：%s", r.text())
	}
	e.fake.result = func(Call) (Result, error) {
		return Result{MCP: &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}, StructuredContent: map[string]any{"card": "4111111111111111"}}}, nil
	}
	if r := e.call(t, "alice", "read", `{"id":"1"}`); strings.Contains(r.text(), "41111") || r.Result.Structured["card"] != "****1111" {
		t.Errorf("上游 MCP 的结果也要盖：%s %v", r.text(), r.Result.Structured)
	}
	if err := e.Check(Server{Slug: "x", Tools: []Published{pub("a", func(p *Published) { p.Mask = &Mask{Types: []string{"nope"}} })}}); err == nil {
		t.Error("不认识的种类应该报错，不能悄悄当没配")
	}
}

func TestDiscover(t *testing.T) {
	desc := func(s string) func(*Published) { return func(p *Published) { p.Description = s } }
	e := start(t, nil,
		pub("getOrderStatus", desc("查询订单的物流状态")), pub("list_customers", desc("列出客户")),
		pub("refund", func(p *Published) { p.Write, p.Confirm, p.Description = true, ConfirmClient, "给订单退款" }))
	e.server = DiscoverSlug
	if n := len(e.send(t, "alice", "tools/list", nil, nil).Result.Tools); n != 3 {
		t.Fatalf("只该有 3 个工具，得到 %d 个", n)
	}
	names := func(user, args string) string {
		var out struct {
			Tools []struct{ Server, Name string }
		}
		json.Unmarshal([]byte(e.call(t, user, "search_tools", args).text()), &out)
		var s []string
		for _, x := range out.Tools {
			s = append(s, x.Server+"/"+x.Name)
		}
		return strings.Join(s, " ")
	}
	for query, want := range map[string]string{
		`{"query":"订单物流到哪了"}`:      "orders/getOrderStatus orders/refund",
		`{"query":"order status"}`: "orders/getOrderStatus",
		`{"query":"customer"}`:     "orders/list_customers",
		`{"query":"天气"}`:           "",
		`{"server":"orders"}`:      "orders/getOrderStatus orders/list_customers orders/refund",
	} {
		if got := names("alice", query); got != want {
			t.Errorf("%s 查到 %q，应为 %q", query, got, want)
		}
	}
	if err := e.Load(Release{Version: "2", Servers: []Server{{Slug: "orders", Instructions: "金额单位为分", Tools: e.Servers()[0].Tools}}}); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string][]string{
		`{"server":"orders","limit":2}`:             {`"name":"getOrderStatus"`, `"name":"list_customers"`, `"more":1`, `"instructions":"金额单位为分"`},
		`{"server":"orders","limit":2,"offset":2}`:  {`"tools":[{"server":"orders","name":"refund"`},
		`{"server":"orders","limit":2,"offset":99}`: {`"tools":[]`},
	} {
		text := e.call(t, "alice", "search_tools", args).text()
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s 的结果里没有 %s：%s", args, w, text)
			}
		}
		if len(want) == 1 && strings.Contains(text, "more") {
			t.Errorf("%s 已经到头了：%s", args, text)
		}
	}
	if got := names("bob", `{"query":"退款"}`); got != "" {
		t.Errorf("bob 没有权限，不该查到：%s", got)
	}
	if r := e.call(t, "alice", "search_tools", `{}`); !strings.Contains(r.text(), `"server":"orders"`) || !strings.Contains(r.text(), `"tools":3`) {
		t.Errorf("不写 query 应该列出 server：%s", r.text())
	}
	if r := e.call(t, "alice", "get_tool", `{"server":"orders","name":"getOrderStatus"}`); !strings.Contains(r.text(), `"inputSchema"`) || strings.Contains(r.text(), "tenant") || !strings.Contains(r.text(), "金额单位为分") {
		t.Errorf("应该给出参数和 MCP Server 的说明，但不含固定参数：%s", r.text())
	}
	call := func(user, name string, more ...map[string]any) reply {
		return e.call(t, user, "call_tool", `{"server":"orders","name":"`+name+`","arguments":{"id":"7"}}`, more...)
	}
	if r := call("alice", "getOrderStatus"); r.text() != `{"id":"7","tenant":"acme"}` || last(e).Tool != "getOrderStatus" || last(e).Server != "orders" {
		t.Errorf("应该调到真正的工具，审计也记真正的工具：%s %+v", r.text(), last(e))
	}
	hidden, missing := call("bob", "refund"), call("bob", "nothing")
	if !hidden.Result.IsError || strings.ReplaceAll(hidden.text(), "refund", "X") != strings.ReplaceAll(missing.text(), "nothing", "X") {
		t.Errorf("没权限和不存在应该看起来一样：%s / %s", hidden.text(), missing.text())
	}
	if a, b := e.call(t, "bob", "get_tool", `{"server":"orders","name":"refund"}`).text(), e.call(t, "bob", "get_tool", `{"server":"orders","name":"nothing"}`).text(); strings.ReplaceAll(a, "refund", "X") != strings.ReplaceAll(b, "nothing", "X") {
		t.Errorf("没权限的工具，参数也不能给看：%s", a)
	}
	before := e.fake.count()
	ask := call("alice", "refund").Result
	if len(ask.InputRequests) != 1 || e.fake.count() != before {
		t.Fatalf("转过去的写操作也要确认：%+v", ask)
	}
	if r := call("alice", "refund", accept(ask.RequestState, "accept")); r.Result.IsError || e.fake.count() != before+1 {
		t.Errorf("确认后应该执行：%s", r.text())
	}
	e.server = "orders"
	other := e.call(t, "alice", "refund", `{"id":"7"}`).Result.RequestState
	if other == "" || e.Load(Release{Servers: []Server{{Slug: DiscoverSlug}}}) == nil {
		t.Error("all 是内置的名字，不能拿来建 server")
	}
}

func TestVisible(t *testing.T) {
	e := start(t, nil, pub("b", nil), pub("a", nil), pub("w", func(p *Published) { p.Write = true }))
	if got := e.Visible(Caller{User: "bob"}); len(got) != 1 || len(got[0].Tools) != 2 || got[0].Tools[0].Name != "a" {
		t.Errorf("bob 该看到 a 和 b：%+v", got)
	}
	e.cfg.Allow = nobody
	if got := e.Visible(Caller{User: "eve"}); len(got) != 0 {
		t.Errorf("什么都不能用，就不该列出 server：%+v", got)
	}
}

// TestFixedInsideBody 固定参数可以在请求体里面，这是 POST 接口最常见的情况。
func TestFixedInsideBody(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"$ref":"#/$defs/Order"},"next":{"$ref":"#/$defs/Order"}},
		"$defs":{"Order":{"type":"object","required":["tenant","sku"],"properties":{"tenant":{"type":"string"},"sku":{"type":"string"}}}}}`)
	fixed := func(path string) func(*Published) {
		return func(p *Published) {
			p.InputSchema, p.Fixed = schema, map[string]json.RawMessage{path: json.RawMessage(`"acme"`)}
		}
	}
	e := start(t, nil, pub("create", fixed("body.tenant")))
	raw, _ := json.Marshal(e.send(t, "alice", "tools/list", nil, nil).Result.Tools[0].InputSchema)
	var s struct {
		Properties map[string]struct {
			Required   []string
			Properties map[string]any
			Ref        string `json:"$ref"`
		}
	}
	json.Unmarshal(raw, &s)
	if b := s.Properties["body"]; b.Properties["tenant"] != nil || len(b.Required) != 1 || s.Properties["next"].Ref == "" {
		t.Errorf("只该藏起 body 里的 tenant：%s", raw)
	}
	if r := e.call(t, "alice", "create", `{"body":{"sku":"a","tenant":"other"}}`); r.text() != `{"body":{"sku":"a","tenant":"acme"}}` {
		t.Errorf("模型给的值应该被盖掉：%s", r.text())
	}
	for _, bad := range []string{"body.nope", "nope.tenant", ""} {
		if e.Check(Server{Slug: "x", Tools: []Published{pub("a", fixed(bad))}}) == nil {
			t.Errorf("%q 不存在，应该报错", bad)
		}
	}
}

func TestFieldHints(t *testing.T) {
	e := start(t, nil, pub("get", func(p *Published) { p.Select, p.Fields = true, []string{"id", "items.sku"} }))
	props := e.send(t, "alice", "tools/list", nil, nil).Result.Tools[0].InputSchema["properties"].(map[string]any)
	if d := fmt.Sprint(props[fieldsArg]); !strings.Contains(d, "id、items.sku") {
		t.Errorf("应该告诉模型有哪些字段：%s", d)
	}
}
