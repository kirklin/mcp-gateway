package control

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"mcp-gateway/discovery"
	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/store"
)

// place 是一个想找到什么就找到什么的来源。
type place struct {
	mu    sync.Mutex
	all   []discovery.Entry
	skip  []string
	err   error
	query discovery.Query
	reads int
}

func (p *place) Find(_ context.Context, q discovery.Query) ([]discovery.Entry, []string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.query, p.reads = q, p.reads+1
	return slices.Clone(p.all), slices.Clone(p.skip), p.err
}

func (p *place) set(all ...discovery.Entry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.all, p.err = all, nil
}

func entry(name string, owners ...string) discovery.Entry {
	return discovery.Entry{Key: "id-" + name, Name: name, Protocol: "http", URL: "http://" + name, Owners: owners}
}

func lookaround(t *testing.T) (*env, *place) {
	p := &place{}
	e := setup(t, Config{Finders: map[string]discovery.Finder{"catalog": p}})
	return e, p
}

func (e *env) discover(in DiscoveryInput) int64 {
	e.t.Helper()
	if in.Name == "" {
		in.Name = "目录"
	}
	if in.Kind == "" {
		in.Kind, in.URL = "catalog", "http://catalog"
	}
	if in.EveryMinutes == 0 {
		in.EveryMinutes = 10
	}
	id, _, err := e.SaveDiscovery(e.t.Context(), e.admin, in)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// found 按名称取找到的服务。
func (e *env) found() map[string]Found {
	e.t.Helper()
	all, err := e.Found(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]Found{}
	for _, f := range all {
		out[f.Name] = f
	}
	return out
}

func (e *env) handle(u *identity.User, action string, names ...string) []FoundFailure {
	e.t.Helper()
	all, ids := e.found(), []int64{}
	for _, n := range names {
		ids = append(ids, all[n].ID)
	}
	failed, err := e.HandleFound(e.t.Context(), u, ids, action)
	if err != nil {
		e.t.Fatal(err)
	}
	return failed
}

func (e *env) sourceNamed(name string) *Source {
	e.t.Helper()
	all, err := e.Sources(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	for _, s := range all {
		if s.Name == name {
			return &s
		}
	}
	return nil
}

// TestDiscovery 走一遍：找到、添加、忽略、消失、又回来、地址变了。
func TestDiscovery(t *testing.T) {
	e, p := lookaround(t)
	ctx := t.Context()
	e.fake.set(tool(get, "查订单", false, ""), tool(refund, "退款", true, ""))
	e.add("manual") // 以前手工添加过的
	p.skip = []string{"broken：缺少地址"}
	p.set(entry("orders", "role:team-orders"), entry("stock"), entry("manual"), entry("old"), discovery.Entry{Name: "soap", Protocol: "soap", URL: "x"}, entry("stock"))
	id := e.discover(DiscoveryInput{Owners: []string{"alice"}, TrustOwners: true})

	d, err := e.discovery(ctx, id)
	if err != nil || d.Found != 4 || d.New != 3 || len(d.Skipped) != 3 || d.CheckedAt == nil {
		t.Fatalf("%+v %v", d, err)
	}
	all := e.found()
	if f := all["manual"]; f.State != "added" || f.Source != "manual" {
		t.Errorf("手工添加过的，要直接对上：%+v", f)
	}
	if o := all["orders"].Owners; !slices.Equal(o, []string{"role:team-orders"}) {
		t.Errorf("来源里写了负责人，以来源为准：%v", o)
	}
	if o := all["stock"].Owners; !slices.Equal(o, []string{"alice"}) {
		t.Errorf("来源里没写，就用默认的：%v", o)
	}
	if n := e.fake.reads["http://orders"]; n != 0 {
		t.Errorf("还没人点添加，不能去读它：%d", n)
	}

	// 只看的人不能添加；负责人可以添加自己负责的，但不能添加别人的。
	if f := e.handle(e.view, "add", "stock"); len(f) != 1 || !strings.Contains(f[0].Error, "仅管理员") {
		t.Errorf("%+v", f)
	}
	if f := e.handle(e.owner, "add", "stock", "orders"); len(f) != 1 || f[0].ID != all["stock"].ID {
		t.Errorf("%+v", f)
	}
	src := e.sourceNamed("orders")
	if src == nil || src.CreatedBy != "olga" || !slices.Equal(src.Owners, []string{"role:team-orders"}) || src.Pending != 2 || src.FoundIn != "目录" || src.MissingSince != nil {
		t.Fatalf("%+v", src)
	}
	if f := e.handle(e.editor, "add", "stock"); len(f) != 0 {
		t.Errorf("%+v", f)
	}
	if s := e.sourceNamed("stock"); s == nil || !slices.Equal(s.Owners, []string{"alice"}) {
		t.Errorf("编辑者添加时，负责人也以来源定好的为准：%+v", s)
	}
	if f := e.handle(e.admin, "ignore", "old"); len(f) != 0 || e.found()["old"].State != "ignored" {
		t.Errorf("%+v", f)
	}

	// 有的不见了，有的搬了家。线上不受影响，只做标记。
	moved := entry("orders", "role:team-orders")
	moved.URL = "http://orders-v2"
	p.set(moved, entry("old"), entry("new"))
	if d, err := e.CheckDiscovery(ctx, e.admin, id); err != nil || d.New != 1 || d.Missing != 2 {
		t.Fatalf("%+v %v", d, err)
	}
	all = e.found()
	if !all["orders"].Outdated || all["old"].State != "ignored" || all["stock"].MissingSince == nil || e.sourceNamed("stock").MissingSince == nil {
		t.Errorf("%+v", all)
	}
	if s := e.sourceNamed("orders"); s.URL != "http://orders" {
		t.Errorf("没人确认之前，服务的地址不能变：%s", s.URL)
	}
	if f := e.handle(e.admin, "add", "orders"); len(f) != 0 {
		t.Errorf("%+v", f)
	}
	if s, f := e.sourceNamed("orders"), e.found()["orders"]; s.URL != "http://orders-v2" || s.ID != src.ID || f.Outdated {
		t.Errorf("%+v %+v", s, f)
	}
	p.set(entry("stock"), moved, entry("old"))
	if d, err := e.CheckDiscovery(ctx, e.admin, id); err != nil || d.Missing != 1 || d.New != 0 {
		t.Errorf("回来了，标记要去掉；没添加就消失的，不用留着：%+v %v", d, err)
	}

	// 删掉的服务不会自己回来，要人来恢复。
	if err := e.DeleteSource(ctx, e.admin, src.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.scan(ctx, id); err != nil || e.found()["orders"].State != "ignored" {
		t.Errorf("%v %+v", err, e.found()["orders"])
	}
	e.handle(e.admin, "restore", "orders")
	if f := e.handle(e.admin, "add", "orders"); len(f) != 0 || e.sourceNamed("orders") == nil {
		t.Errorf("%+v", f)
	}

	// 读不到的时候，什么都不改。
	p.err = errors.New("dial tcp 10.0.0.1:80: connect: connection refused")
	if _, err := e.CheckDiscovery(ctx, e.admin, id); status(err) != 422 || !strings.Contains(err.Error(), "获取服务列表失败：无法连接 10.0.0.1:80") {
		t.Errorf("%v", err)
	}
	if d, _ := e.discovery(ctx, id); d.Failures != 1 || d.Error == "" || d.Found != 4 {
		t.Errorf("%+v", d)
	}
	if err := e.DeleteDiscovery(ctx, e.admin, id); err != nil {
		t.Fatal(err)
	}
	if e.sourceNamed("orders") == nil || len(e.found()) != 0 {
		t.Error("删掉来源，已添加的服务要留着")
	}
}

// TestAutoAdd 自动添加：服务、MCP Server 一起建好，之后新增的工具也自动进组，只剩审核和发布要人做。
func TestAutoAdd(t *testing.T) {
	e, p := lookaround(t)
	ctx := t.Context()
	e.fake.set(tool(get, "查订单", false, ""), tool(refund, "退款", true, ""))
	e.server("stock") // 已经有同名的 MCP Server
	names := []discovery.Entry{entry("orders", "role:team-orders"), entry("stock"), {Key: "shop/cart", Name: "购物车", Protocol: "http", URL: "http://cart"}}
	for i := range 20 {
		names = append(names, entry(fmt.Sprint("s", i)))
	}
	p.set(names...)
	id := e.discover(DiscoveryInput{Auto: true, Grouped: true, TrustOwners: true})
	run := func() {
		var wg sync.WaitGroup
		for range 3 { // 几个副本同时跑
			wg.Go(func() { drain(ctx, e.scanOne); drain(ctx, e.adoptOne) })
		}
		wg.Wait()
	}
	run()
	if d, err := e.discovery(ctx, id); err != nil || d.New != 0 || d.Found != 23 {
		t.Fatalf("%+v %v", d, err)
	}
	if n, err := store.Value[int](ctx, e.db, `select count(*) from changes where action = '添加上游服务' and actor = '系统'`); err != nil || n != 23 {
		t.Errorf("每个服务只能添加一次：%d %v", n, err)
	}
	all, err := e.Servers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string]Server{}
	for _, v := range all {
		groups[v.Slug] = v
	}
	if g := groups["orders"]; g.Tools != 2 || g.Follows == nil || !slices.Equal(g.Owners, []string{"role:team-orders"}) || g.Live != 0 {
		t.Errorf("%+v", g)
	}
	if g := groups["stock"]; g.Tools != 0 || g.Follows != nil {
		t.Errorf("同名的 MCP Server 是别人的，不能动：%+v", g)
	}
	if g := groups["shop-cart"]; g.Tools != 2 || g.Title != "购物车" {
		t.Errorf("名称不能当地址，就用编号：%+v", g)
	}
	d, err := e.Server(ctx, groups["orders"].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range d.Items {
		if want := map[bool]string{true: gateway.ConfirmClient}[it.Write]; it.Confirm != want || !it.Projection {
			t.Errorf("设置要和手工添加时一样：%+v", it)
		}
	}

	// 负责人自己就能走完：审核、发布。之后服务新增了接口，也会自动进组。
	owner := func(d *Detail) {
		t.Helper()
		if err := e.Review(ctx, e.owner, Decision{Revision: d.Next.ID, Edits: d.Next.Edits, Approve: true}); err != nil {
			t.Fatal(err)
		}
	}
	src := e.sourceNamed("orders")
	pick := func(key string) *Detail {
		t.Helper()
		id, err := store.Value[int64](ctx, e.db, `select id from tools where source_id = $1 and key = $2`, src.ID, key)
		if err != nil {
			t.Fatal(err)
		}
		d, err := e.Tool(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	owner(pick(get))
	plan, err := e.Plan(ctx, e.owner, groups["orders"].ID)
	if err != nil || len(plan.Left) != 1 {
		t.Fatalf("%+v %v", plan, err)
	}
	if n, err := e.Publish(ctx, e.owner, groups["orders"].ID, plan.Hash, ""); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	const cancel = "POST /orders/{id}/cancel"
	e.fake.set(tool(get, "查订单", false, ""), tool(refund, "退款", true, ""), tool(cancel, "取消订单", true, ""))
	if _, err := e.CheckSource(ctx, e.owner, src.ID); err != nil {
		t.Fatal(err)
	}
	owner(pick(cancel))
	if plan, err = e.Plan(ctx, e.owner, groups["orders"].ID); err != nil || len(plan.Changes) != 1 {
		t.Errorf("新增的接口要自动进组：%+v %v", plan, err)
	}

	// 地址变了，服务跟着变，线上还是原来的。
	moved := entry("orders", "olga")
	moved.URL = "http://orders-v2"
	p.set(moved, entry("stock"))
	if err := e.scan(ctx, id); err != nil {
		t.Fatal(err)
	}
	run()
	if s := e.sourceNamed("orders"); s.URL != "http://orders-v2" || !slices.Equal(s.Owners, []string{"olga"}) {
		t.Errorf("%+v", s)
	}
	if s := e.sourceNamed("s1"); s == nil || s.MissingSince == nil {
		t.Errorf("不见了的服务，自动模式下也不能删：%+v", s)
	}

	// 人忽略了的，自动模式也不能加回来。
	if err := e.DeleteSource(ctx, e.admin, e.sourceNamed("stock").ID); err != nil {
		t.Fatal(err)
	}
	if err := e.scan(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(ctx, `update found set retry_at = now()`); err != nil {
		t.Fatal(err)
	}
	run()
	if s, f := e.sourceNamed("stock"), e.found()["stock"]; s != nil || f.State != "ignored" {
		t.Errorf("%+v %+v", s, f)
	}
}

// TestAutoAddFailures 有的服务加不了，不能影响其他的，原因要留下来。
func TestAutoAddFailures(t *testing.T) {
	e, p := lookaround(t)
	ctx := t.Context()
	e.fake.set(tool(get, "查订单", false, ""))
	e.add("orders")
	taken := entry("orders") // 同名，但不是同一个服务
	taken.URL = "http://other-orders"
	same := discovery.Entry{Name: "x", Protocol: "http", URL: "http://x"}
	p.set(taken, same)
	e.discover(DiscoveryInput{Auto: true})
	e.fake.needs = map[string][]string{"http://x": {"http://elsewhere"}} // 文档里写的是另一台主机
	drain(ctx, e.adoptOne)
	if s := e.sourceNamed("id-orders"); s == nil || s.URL != "http://other-orders" {
		t.Errorf("名称被占用，就用编号当名称：%+v", s)
	}
	f := e.found()["x"]
	if f.State != "new" || !strings.Contains(f.Error, "http://elsewhere") {
		t.Fatalf("地址在另一台主机上，要人来核对：%+v", f)
	}
	if e.adoptOne(ctx) {
		t.Error("刚失败过，不能马上重试")
	}
	e.fake.needs = map[string][]string{"http://x": {"http://elsewhere", "http://x/v1"}}
	if failed := e.handle(e.admin, "add", "x"); len(failed) != 0 {
		t.Errorf("%+v", failed)
	}
	if s := e.sourceNamed("x"); s == nil || s.Options["baseURL"] != "http://x/v1" {
		t.Errorf("和文档在同一台主机上，可以直接用：%+v", s)
	}

	// 在表单里改好再添加，也算是添加了找到的这个服务。
	p.set(entry("y", "role:team-orders"))
	if err := e.scan(ctx, e.found()["x"].DiscoveryID); err != nil {
		t.Fatal(err)
	}
	y := e.found()["y"].ID
	in := SourceInput{FoundID: &y, Name: "改过的名称", Protocol: "http", URL: "http://y", Owners: []string{"ed"}}
	if _, err := e.SaveSource(ctx, e.editor, in); err != nil {
		t.Fatal(err)
	}
	if s, f := e.sourceNamed("改过的名称"), e.found()["y"]; s == nil || len(s.Owners) != 0 || f.State != "added" || f.Source != "改过的名称" {
		t.Errorf("编辑者不能借这个机会给自己加上负责人：%+v %+v", s, f)
	}
	if _, err := e.SaveSource(ctx, e.editor, in); status(err) != 409 {
		t.Errorf("添加过的不能再添加一遍：%v", err)
	}
	for in, want := range map[*DiscoveryInput]string{
		{Kind: "catalog", URL: "x", EveryMinutes: 1}:             "请填写名称",
		{Name: "a", Kind: "nope", EveryMinutes: 1}:               "请选择发现源",
		{Name: "a", Kind: "catalog", EveryMinutes: 1}:            "请填写服务目录地址",
		{Name: "a", Kind: "catalog", URL: "x"}:                   "间隔需在1分钟到7天之间",
		{Name: "目录", Kind: "catalog", URL: "x", EveryMinutes: 1}: `名称"目录"已被使用`,
	} {
		if _, _, err := e.SaveDiscovery(ctx, e.admin, *in); err == nil || err.Error() != want {
			t.Errorf("%+v：%v，应为 %s", in, err, want)
		}
	}
	if _, _, err := e.SaveDiscovery(ctx, e.editor, DiscoveryInput{Name: "b", Kind: "catalog", URL: "x", EveryMinutes: 1}); status(err) != 403 {
		t.Errorf("%v", err)
	}
	personal, err := store.Value[int64](ctx, e.db, `insert into credentials (name, kind, hosts, config, updated_by) values ('p', 'user', '{}', '{}', 'root') returning id`)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.SaveDiscovery(ctx, e.admin, DiscoveryInput{Name: "b", Kind: "catalog", URL: "x", EveryMinutes: 1, UseCredential: &personal}); status(err) != 400 {
		t.Errorf("没有人在场，不能用需要用户授权的凭证：%v", err)
	}
}

// TestReport 服务主动上报。
func TestReport(t *testing.T) {
	e, _ := lookaround(t)
	ctx := t.Context()
	e.fake.set(tool(get, "查订单", false, ""))
	id, token, err := e.SaveDiscovery(ctx, e.admin, DiscoveryInput{Name: "上报", Kind: Register, EveryMinutes: 10, Auto: true})
	if err != nil || !strings.HasPrefix(token, tokenPrefix) {
		t.Fatalf("%q %v", token, err)
	}
	orders := discovery.Entry{Name: "orders", Protocol: "http", URL: "http://orders:8080", Owners: []string{"mallory"}}
	if _, err := e.Report(ctx, "mgr_wrong", orders); status(err) != 401 {
		t.Errorf("%v", err)
	}
	var wg sync.WaitGroup
	for range 8 { // 同一个服务的几个副本一起上报
		wg.Go(func() {
			if r, err := e.Report(ctx, token, orders); err != nil || r.State != "new" || r.Every != 200 {
				t.Errorf("%+v %v", r, err)
			}
		})
	}
	wg.Wait()
	select {
	case <-e.wake:
	default:
		t.Error("要马上去添加，不用等下一轮")
	}
	drain(ctx, e.adoptOne)
	if r, err := e.Report(ctx, token, orders); err != nil || r.State != "added" {
		t.Errorf("%+v %v", r, err)
	}
	if s := e.sourceNamed("orders"); s == nil || len(s.Owners) != 0 {
		t.Errorf("没勾选以来源为准，上报里写的负责人不能算数：%+v", s)
	}
	e.Protocols["http-ext"] = e.fake
	for want, bad := range map[string]discovery.Entry{"缺少地址": {Name: "a", Protocol: "http"}, `暂不支持协议类型"x"`: {Name: "a", Protocol: "x", URL: "u"}, "仅支持注册内部服务": {Name: "a", Protocol: "http-ext", URL: "https://a"}} {
		if _, err := e.Report(ctx, token, bad); status(err) != 400 || err.Error() != want {
			t.Errorf("%v，应为 %s", err, want)
		}
	}

	next, err := e.RotateToken(ctx, e.admin, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{token, next} {
		if _, err := e.Report(ctx, tok, orders); err != nil {
			t.Errorf("刚换令牌时，新旧都要能用：%v", err)
		}
	}
	if _, err := e.db.Exec(ctx, `update discoveries set old_until = now() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Report(ctx, token, orders); status(err) != 401 {
		t.Errorf("过了一天，旧的不能再用：%v", err)
	}

	// 很久没上报，算是消失了；再上报就恢复。
	if _, err := e.Report(ctx, next, discovery.Entry{Name: "late", Protocol: "http", URL: "http://late"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(ctx, `update found set seen_at = now() - interval '11 minutes'`); err != nil {
		t.Fatal(err)
	}
	if d, err := e.CheckDiscovery(ctx, e.admin, id); err != nil || d.Missing != 1 || d.New != 0 {
		t.Errorf("%+v %v", d, err)
	}
	if _, err := e.Report(ctx, next, orders); err != nil || e.found()["orders"].MissingSince != nil {
		t.Errorf("%v %+v", err, e.found())
	}
	if n, err := store.Value[int](ctx, e.db, `select count(*) from changes where detail::text like '%mgr_%'`); err != nil || n != 0 {
		t.Errorf("审计日志里不能有令牌：%d %v", n, err)
	}
}
