package web

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"mcp-gateway/store/storetest"
)

// TestCuts 每一格的开头都落在看的人那里的整点或零点，最后一格包含现在。
func TestCuts(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 30, 15, 42, 7, 9, shanghai)
	for _, c := range []struct {
		span        string
		now         time.Time
		n           int
		first, last string
	}{
		{"", now, 24, "2026-03-29 16:00", "2026-03-30 15:00"},
		{"week", now, 28, "2026-03-23 18:00", "2026-03-30 12:00"},
		{"month", now, 30, "2026-03-01 00:00", "2026-03-30 00:00"},
		{"month", now.In(berlin), 30, "2026-03-01 00:00", "2026-03-30 00:00"}, // 中间有一天只有23小时
	} {
		at := cuts(c.span, c.now)
		const f = "2006-01-02 15:04"
		if len(at) != c.n || at[0].Format(f) != c.first || at[c.n-1].Format(f) != c.last || at[c.n-1].After(c.now) {
			t.Errorf("%s：%d格，从%v到%v", c.span, len(at), at[0], at[len(at)-1])
		}
		for i := range at[1:] {
			if !at[i].Before(at[i+1]) {
				t.Errorf("%s：第%d格没有往后走：%v %v", c.span, i, at[i], at[i+1])
			}
		}
	}
}

func TestSpanOf(t *testing.T) {
	at := spanOf(httptest.NewRequest("GET", "/?span=month&zone=../../etc", nil)) // 认不出的时区按 UTC 算
	if len(at) != 30 || at[0].Location() != time.UTC || at[0].Hour() != 0 {
		t.Errorf("%v", at)
	}
}

// TestTrend 每次调用只算进一格，合计等于各格之和，上个周期只在日志够早时才有。
func TestTrend(t *testing.T) {
	ctx := t.Context()
	db := storetest.New(t)
	at := cuts("", time.Now())
	add := func(when time.Time, user, outcome string, ms int) {
		t.Helper()
		if _, err := db.Exec(ctx, `insert into calls (at, user_name, agent, server, tool, write, outcome, ms) values ($1, $2, 'x', 'orders', 'get', false, $3, $4)`, when, user, outcome, ms); err != nil {
			t.Fatal(err)
		}
	}
	add(at[0], "a", "ok", 10) // 正好在边上的算进后一格
	add(at[0].Add(-time.Second), "a", "ok", 500)
	add(at[1].Add(-time.Second), "a", "failed", 20)
	add(at[23], "b", "denied", 30)
	c := &console{Config: Config{DB: db}}
	out, err := c.trend(ctx, at, "true")
	if err != nil {
		t.Fatal(err)
	}
	if out.Slots[0].tally != (tally{1, 0, 1}) || out.Slots[23].tally != (tally{0, 1, 0}) || out.Total.tally != (tally{1, 1, 1}) || out.Slots[23].P95 != 30 {
		t.Errorf("%+v", out)
	}
	if out.Before != nil {
		t.Error("日志没有那么早，不能拿来对比")
	}
	add(at[0].Add(-48*time.Hour), "a", "ok", 1)
	if out, err = c.trend(ctx, at, "user_name = $3", "a"); err != nil || out.Before == nil || out.Before.tally != (tally{OK: 1}) || out.Before.P95 != 500 || out.Total.tally != (tally{1, 0, 1}) {
		t.Errorf("%v %+v %+v", err, out.Before, out.Total)
	}
}

// TestRanks 四个排行各按自己的一项合计。不属于哪个 MCP Server 的调用，不进 MCP Server 的排行。
func TestRanks(t *testing.T) {
	ctx := t.Context()
	db := storetest.New(t)
	for _, c := range [][5]string{{"a", "Cursor", "orders", "get", "ok"}, {"a", "Cursor", "users", "get", "ok"}, {"b", "Cursor", "orders", "list", "failed"}, {"", "@bot", "orders", "get", "ok"}, {"a", "@bot", "", "search", "ok"}} {
		if _, err := db.Exec(ctx, `insert into calls (at, user_name, agent, server, tool, outcome, write, ms) values (now(), $1, $2, $3, $4, $5, false, 1)`, c[0], c[1], c[2], c[3], c[4]); err != nil {
			t.Fatal(err)
		}
	}
	c := &console{Config: Config{DB: db}}
	got, err := c.stats(ctx, nil, httptest.NewRequest("GET", "/stats", nil), none{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	var out struct{ Tools, Servers, Callers, Clients []ranked }
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	show := func(list []ranked) (s string) {
		for _, r := range list {
			s += fmt.Sprintf("%s/%s/%s/%s=%d+%d ", r.Server, r.Tool, r.User, r.Agent, r.OK, r.Failed)
		}
		return s
	}
	for _, x := range [][2]string{
		{show(out.Tools), "orders/get//=2+0 /search//=1+0 orders/list//=0+1 users/get//=1+0 "},
		{show(out.Servers), "orders///=2+1 users///=1+0 "},
		{show(out.Callers), "//a/=3+0 ///@bot=1+0 //b/=0+1 "},
		{show(out.Clients), "///Cursor=2+1 ///@bot=2+0 "},
	} {
		if x[0] != x[1] {
			t.Errorf("得到 %q，应该是 %q", x[0], x[1])
		}
	}
}

func TestLeaders(t *testing.T) {
	all := []ranked{}
	for i := range 40 {
		all = append(all, ranked{Tool: string(rune('A' + i)), tally: tally{OK: 1000 - i}})
	}
	all[20].Failed, all[30].P95, all[39].Other = 5, 900, 900
	out := leaders(all)
	has := map[string]bool{}
	for _, r := range out {
		has[r.Tool] = true
	}
	if !has[all[0].Tool] || !has[all[20].Tool] || !has[all[30].Tool] || !has[all[39].Tool] || len(out) > 4*maxRanked {
		t.Errorf("%v", out)
	}
	if leaders(nil) == nil {
		t.Error("没有调用时要返回空的列表")
	}
}
