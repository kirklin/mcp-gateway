package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"mcp-gateway/control"
	"mcp-gateway/identity"
	"mcp-gateway/store"
	"mcp-gateway/store/storetest"
)

// TestScale 量一量规模大了以后怎么样：500个服务、5000个工具、800个 MCP Server、500条访问策略。
// 跑一次约一分钟，平时跳过：
//
//	SCALE=1 go test -count=1 -run Scale -v ./cmd/gateway
func TestScale(t *testing.T) {
	if os.Getenv("SCALE") == "" {
		t.Skip("设置 SCALE=1 才运行")
	}
	const sources, each, groups, perGroup, rules = 500, 10, 800, 10, 500
	verbs := []string{"查询", "搜索", "统计", "导出", "核对", "创建", "更新", "取消", "同步", "重算"}
	things := []string{"订单", "退款", "库存", "物流单", "优惠券", "发票", "门店", "排班", "合同", "报表", "会员", "评价", "车辆", "路线", "司机", "账单", "结算单", "工单", "通知", "配置"}
	about := func(i, j int) string {
		return fmt.Sprintf("%s第%d个团队的%s", verbs[j], i, things[(i+j)%len(things)])
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var i int
		if n, _ := fmt.Sscanf(r.URL.Path, "/doc/%d", &i); n == 0 {
			io.WriteString(w, `{"id":"A1002","status":"paid","amountCents":129900,"items":["键盘","键帽"]}`)
			return
		}
		paths := map[string]any{}
		for j := range each {
			method := "get"
			if j >= 5 {
				method = "post"
			}
			paths[fmt.Sprintf("/s%d/op%d/{id}", i, j)] = map[string]any{method: map[string]any{
				"operationId": fmt.Sprintf("team%d_op%d", i, j), "summary": about(i, j), "description": "按编号处理，只能处理自己团队的数据。金额的单位是分，时间按北京时间。",
				"parameters": []any{
					map[string]any{"name": "id", "in": "path", "required": true, "description": "编号", "schema": map[string]any{"type": "string"}},
					map[string]any{"name": "from", "in": "query", "description": "开始日期", "schema": map[string]any{"type": "string", "format": "date"}},
					map[string]any{"name": "status", "in": "query", "description": "状态", "schema": map[string]any{"type": "string", "enum": []string{"paid", "shipped", "refunded"}}},
					map[string]any{"name": "limit", "in": "query", "description": "最多返回的数量", "schema": map[string]any{"type": "integer", "maximum": 100}},
				},
				"responses": map[string]any{"200": map[string]any{"description": "ok", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}, "status": map[string]any{"type": "string"}, "amountCents": map[string]any{"type": "integer"}}}}}}},
			}}
		}
		json.NewEncoder(w).Encode(map[string]any{"openapi": "3.0.3", "info": map[string]any{"title": "x", "version": "1"}, "paths": paths})
	}))
	t.Cleanup(backend.Close)

	ctx, dsn := t.Context(), storetest.NewDSN(t)
	base := "http://" + freeAddr(t)
	c := launch(t, dsn, base, "control", func(cfg *config) { cfg.Addr = strings.TrimPrefix(base, "http://") })
	until(t, "建好管理员", func() bool {
		some, err := store.Value[bool](ctx, c.db, `select exists (select 1 from users)`)
		return err == nil && some
	})
	step := func(what string, f func() error) time.Duration {
		t.Helper()
		start := time.Now()
		if err := f(); err != nil {
			t.Fatalf("%s：%v", what, err)
		}
		d := time.Since(start)
		t.Logf("%-28s %v", what, d.Round(time.Millisecond))
		return d
	}
	// many 同时做 8 件，和几个人一起操作差不多
	many := func(n int, f func(i int) error) func() error {
		return func() error {
			var g errgroup.Group
			g.SetLimit(8)
			for i := range n {
				g.Go(func() error { return f(i) })
			}
			return g.Wait()
		}
	}

	step("添加500个服务", many(sources, func(i int) error {
		_, err := c.control.SaveSource(ctx, admin, control.SourceInput{Name: fmt.Sprintf("team%d", i), Protocol: "http", URL: fmt.Sprintf("%s/doc/%d", backend.URL, i), Options: map[string]string{"baseURL": backend.URL}, Owners: []string{fmt.Sprintf("role:team%d", i)}})
		return err
	}))
	pending, err := c.control.Pending(ctx)
	if err != nil || len(pending) != sources*each {
		t.Fatal(len(pending), err)
	}
	step("审核通过5000个工具", many(len(pending), func(i int) error {
		return c.control.Review(ctx, admin, control.Decision{Revision: pending[i].Next.ID, Edits: pending[i].Next.Edits, Approve: true})
	}))
	ids := make([]int64, groups)
	step("添加800个 MCP Server", many(groups, func(i int) error {
		id, err := c.control.SaveServer(ctx, admin, control.Server{Slug: fmt.Sprintf("group%d", i), Title: things[i%len(things)]})
		if err != nil {
			return err
		}
		ids[i] = id
		var tools []control.ServerTool
		for j := range perGroup {
			tools = append(tools, control.ServerTool{ToolID: pending[(i*7+j*13)%len(pending)].ID, Projection: true, RatePerMin: 1_000_000_000})
		}
		return c.control.SetTools(ctx, admin, id, tools)
	}))
	release := func(i int) error {
		plan, err := c.control.Plan(ctx, admin, ids[i])
		if err != nil {
			return err
		}
		_, err = c.control.Publish(ctx, admin, ids[i], plan.Hash, "")
		return err
	}
	step("逐个发布800个 MCP Server", many(groups, release))
	step("添加500条访问策略", many(rules, func(i int) error {
		_, err := c.identity.AddPolicy(ctx, "admin", identity.Policy{Subject: fmt.Sprintf("role:team%d", i), Agent: "*", Server: fmt.Sprintf("group%d", i), Tool: "*", Access: "all", Effect: "allow"})
		return err
	}))
	if _, err := c.identity.AddPolicy(ctx, "admin", identity.Policy{Subject: "role:admin", Agent: "*", Server: "*", Tool: "*", Access: "all", Effect: "allow"}); err != nil {
		t.Fatal(err)
	}
	until(t, "管理端也换上新版本", func() bool { return len(c.gateway.Servers()) == groups })
	root := signIn(t, base, "admin", adminPassword)
	pages := func(when string) {
		t.Helper()
		for _, p := range []string{"/overview", "/stats", "/stats?span=month", "/calls/trend?server=group1", "/sources", "/tools", "/servers", "/unpublished", "/rollouts", "/policies", "/calls", "/changes", "/mine"} {
			start := time.Now()
			root.api("GET", p, "", nil)
			if d := time.Since(start); d > 100*time.Millisecond {
				t.Logf("%s，控制台取 %s 用了%v", when, p, d.Round(time.Millisecond))
				if d > time.Second {
					t.Errorf("%s 太慢", p)
				}
			}
		}
	}
	pages("数据齐了")

	heap := func() float64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return float64(m.HeapAlloc) / (1 << 20)
	}
	before := heap()
	var d *node
	step("数据面启动，全部加载好", func() error {
		d = launch(t, dsn, base, "data", nil)
		until(t, "加载好", func() bool {
			res, err := http.Get("http://" + d.OpsAddr + "/readyz")
			if err != nil {
				return false
			}
			res.Body.Close()
			return res.StatusCode == 200
		})
		return nil
	})
	t.Logf("%-28s %.0fMB", "数据面多用的内存", heap()-before)

	token := root.token()
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 1000}}
	ask := func(slug, tool, args string) (string, error) {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s,"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`, tool, args)
		req, _ := http.NewRequest("POST", "http://"+d.Addr+"/"+slug+"/mcp", strings.NewReader(body))
		req.Header = http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"}, "Authorization": {"Bearer " + token},
			"Mcp-Protocol-Version": {"2026-07-28"}, "Mcp-Method": {"tools/call"}, "Mcp-Name": {tool}}
		res, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err == nil && (res.StatusCode != 200 || !bytes.Contains(raw, []byte(`"structuredContent"`))) {
			err = fmt.Errorf("%s/%s：%d %.300s", slug, tool, res.StatusCode, raw)
		}
		return string(raw), err
	}
	measure := func(what string, workers int, span time.Duration, f func() error) time.Duration {
		t.Helper()
		all := make([][]time.Duration, workers)
		start := time.Now()
		var g errgroup.Group
		for w := range workers {
			g.Go(func() error {
				for time.Since(start) < span {
					one := time.Now()
					if err := f(); err != nil {
						return err
					}
					all[w] = append(all[w], time.Since(one))
				}
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			t.Fatal(what, err)
		}
		took := slices.Sorted(slices.Values(slices.Concat(all...)))
		at := func(p float64) time.Duration {
			return took[int(float64(len(took)-1)*p)].Round(10 * time.Microsecond)
		}
		t.Logf("%-28s 每秒%.0f次，中位数%v，95%%在%v内，99%%在%v内", what, float64(len(took))/time.Since(start).Seconds(), at(.5), at(.95), at(.99))
		return at(.95)
	}
	call := func() error {
		i := rand.IntN(groups)
		tool := pending[(i*7+rand.IntN(perGroup)*13)%len(pending)].Name
		_, err := ask(fmt.Sprintf("group%d", i), tool, `{"id":"A1002"}`)
		return err
	}
	if one := measure("一个一个调用，随机换工具", 1, 4*time.Second, call); one > 20*time.Millisecond {
		t.Errorf("太慢：%v", one)
	}
	measure("64个同时调用", 64, 6*time.Second, call)
	find := func() error {
		i, j := rand.IntN(sources), rand.IntN(each)
		raw, err := ask("all", "search_tools", fmt.Sprintf(`{"query":%q}`, about(i, j)))
		if err == nil && !strings.Contains(raw, `team`) {
			err = fmt.Errorf("没找到：%s", raw)
		}
		return err
	}
	if one := measure("在5000个工具中搜索", 1, 4*time.Second, find); one > 200*time.Millisecond {
		t.Errorf("太慢：%v", one)
	}
	measure("8个同时搜索", 8, 4*time.Second, find)

	// 一边有人调用，一边发布，看新版本多久能用，调用会不会受影响。
	var failed, during atomic.Int64
	stop := make(chan struct{})
	var g errgroup.Group
	for range 16 {
		g.Go(func() error {
			for {
				select {
				case <-stop:
					return nil
				default:
				}
				during.Add(1)
				if err := call(); err != nil {
					failed.Add(1)
				}
			}
		})
	}
	var waits []time.Duration
	for i := range 20 {
		items, err := c.control.Server(ctx, ids[i])
		if err != nil {
			t.Fatal(err)
		}
		tools := []control.ServerTool{}
		for _, it := range items.Items {
			tools = append(tools, it.ServerTool)
		}
		extra := fmt.Sprintf("extra%d", i)
		tools = append(tools, control.ServerTool{ToolID: pending[(i*7+5)%len(pending)].ID, Alias: extra, RatePerMin: 1_000_000_000})
		if err := c.control.SetTools(ctx, admin, ids[i], tools); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if err := release(i); err != nil {
			t.Fatal(err)
		}
		until(t, "数据面换上新版本", func() bool { _, err := ask(fmt.Sprintf("group%d", i), extra, `{"id":"A1002"}`); return err == nil })
		waits = append(waits, time.Since(start))
	}
	close(stop)
	g.Wait()
	slices.Sort(waits)
	t.Logf("%-28s 中位数%v，最慢%v", "从点发布到能用", waits[len(waits)/2].Round(time.Millisecond), waits[len(waits)-1].Round(time.Millisecond))
	t.Logf("%-28s 共%d次调用，%d次失败", "发布期间", during.Load(), failed.Load())
	time.Sleep(3 * time.Second) // 等调用日志写完
	n, err := store.Value[int](ctx, c.db, `select count(*) from calls`)
	if err != nil {
		t.Fatal(err)
	}
	pages(fmt.Sprintf("有%d条调用日志", n))
	if failed.Load() > 0 {
		t.Error("发布不能影响正在进行的调用")
	}
}
