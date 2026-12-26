package web

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"mcp-gateway/store"
)

// 概览和调用日志上的统计：选一段时间，看总数、趋势、和上个周期的对比，以及排行。

// tally 是调用次数。
type tally struct {
	OK     int `json:"ok"`     // 成功
	Other  int `json:"other"`  // 没有成功，但不是网关或后端的故障，例如没权限、参数不对
	Failed int `json:"failed"` // 故障
}

func (t tally) total() int { return t.OK + t.Other + t.Failed }

const outcomes = `count(*) filter (where outcome = 'ok')::int as ok, count(*) filter (where outcome not in ('ok', 'failed', 'broken'))::int as other, count(*) filter (where outcome in ('failed', 'broken'))::int as failed`

const p95 = `coalesce(percentile_cont(0.95) within group (order by ms), 0) as p95`

// cuts 把到现在为止的一段时间切成若干格，返回每一格的开头，最后一格还没有过完。
// 按天切时，一天从看的人那里的零点算起。
func cuts(span string, now time.Time) []time.Time {
	y, m, d := now.Date()
	var n int
	var at func(i int) time.Time // 往前数第几格
	switch span {
	case "week":
		quarter := now.Hour() / 6
		n, at = 28, func(i int) time.Time { return time.Date(y, m, d, (quarter-i)*6, 0, 0, 0, now.Location()) }
	case "month":
		n, at = 30, func(i int) time.Time { return time.Date(y, m, d-i, 0, 0, 0, 0, now.Location()) }
	default:
		hour := now.Add(-time.Duration(now.Minute())*time.Minute - time.Duration(now.Second())*time.Second - time.Duration(now.Nanosecond()))
		n, at = 24, func(i int) time.Time { return hour.Add(-time.Duration(i) * time.Hour) }
	}
	out := make([]time.Time, n)
	for i := range out {
		out[n-1-i] = at(i)
	}
	return out
}

// spanOf 读出请求要看哪段时间。zone 是看的人所在的时区，例如 Asia/Shanghai。
func spanOf(r *http.Request) []time.Time {
	loc, err := time.LoadLocation(r.URL.Query().Get("zone"))
	if err != nil {
		loc = time.UTC
	}
	return cuts(r.URL.Query().Get("span"), time.Now().In(loc))
}

type slot struct {
	At time.Time `json:"at"`
	tally
	P95 float64 `json:"p95"` // 毫秒
}

type trend struct {
	Slots  []slot `json:"slots"`
	Total  slot   `json:"total"`
	Before *slot  `json:"before,omitempty"` // 上个周期，日志没有那么早时没有
}

// trend 统计符合条件的调用。where 里的参数从 $3 开始。
func (c *console) trend(ctx context.Context, at []time.Time, where string, args ...any) (trend, error) {
	t := trend{Slots: make([]slot, len(at)), Total: slot{At: at[0]}}
	for i := range at {
		t.Slots[i].At = at[i]
	}
	before := at[0].Add(at[0].Sub(time.Now())) // 和这个周期一样长
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		rows, err := store.All[struct {
			N int // 0 是合计
			tally
			P95 float64
		}](ctx, c.DB, `select coalesce(n, 0) as n, `+outcomes+`, `+p95+` from (select width_bucket(at, $1::timestamptz[]) as n, outcome, ms from calls where at >= $2 and `+where+`) c group by grouping sets ((n), ())`,
			append([]any{at, at[0]}, args...)...)
		for _, r := range rows {
			s := &t.Total
			if r.N > 0 {
				s = &t.Slots[r.N-1]
			}
			s.tally, s.P95 = r.tally, r.P95
		}
		return err
	})
	g.Go(func() error {
		old, err := store.One[struct {
			Known bool // 日志有没有那么早
			tally
			P95 float64
		}](ctx, c.DB, `select coalesce((select min(at) from calls) <= $1, false) as known, `+outcomes+`, `+p95+` from calls where at >= $1 and at < $2 and `+where, append([]any{before, at[0]}, args...)...)
		if err == nil && old.Known {
			t.Before = &slot{At: before, tally: old.tally, P95: old.P95}
		}
		return err
	})
	return t, g.Wait()
}

// ranked 是排行里的一项。
type ranked struct {
	Server string `json:"server,omitempty"`
	Tool   string `json:"tool,omitempty"`
	User   string `json:"user,omitempty"`
	Agent  string `json:"agent,omitempty"` // 客户端。在调用方的排行里，以机器身份调用时才有
	tally
	P95 float64 `json:"p95"`
}

// maxRanked 是一个排行最多几项。
const maxRanked = 8

// leaders 留下按任何一种排法能进前几名的，由界面按选中的指标再排。
func leaders(all []ranked) []ranked {
	keep := map[int]bool{}
	order := make([]int, len(all))
	for i := range order {
		order[i] = i
	}
	for _, by := range []func(r ranked) float64{
		func(r ranked) float64 { return float64(r.total()) },
		func(r ranked) float64 { return float64(r.Failed) },
		func(r ranked) float64 { return float64(r.total()-r.OK) / float64(max(r.total(), 1)) },
		func(r ranked) float64 { return r.P95 },
	} {
		slices.SortStableFunc(order, func(a, b int) int {
			return cmp.Or(cmp.Compare(by(all[b]), by(all[a])), cmp.Compare(all[b].total(), all[a].total()))
		})
		for _, i := range order[:min(len(order), maxRanked)] {
			keep[i] = true
		}
	}
	out := []ranked{}
	for i, r := range all {
		if keep[i] {
			out = append(out, r)
		}
	}
	return out
}

func (c *console) stats(ctx context.Context, _ *user, r *http.Request, _ none) (any, error) {
	at := spanOf(r)
	var out struct {
		trend
		Tools   []ranked `json:"tools"`
		Servers []ranked `json:"servers"`
		Callers []ranked `json:"callers"`
		Clients []ranked `json:"clients"`
	}
	g, ctx := errgroup.WithContext(ctx) // 互不相干的几次查询，一起查省时间
	g.Go(func() (err error) {
		out.trend, err = c.trend(ctx, at, "true")
		return err
	})
	rank := func(to *[]ranked, server, tool, user, agent, where string) {
		g.Go(func() error {
			all, err := store.All[ranked](ctx, c.DB, `select `+server+` as server, `+tool+` as tool, `+user+` as "user", `+agent+` as agent, `+outcomes+`, `+p95+` from calls where at >= $1 and `+where+` group by 1, 2, 3, 4 order by count(*) desc, 1, 2, 3, 4`, at[0])
			*to = leaders(all)
			return err
		})
	}
	rank(&out.Tools, `server`, `tool`, `''`, `''`, `true`)
	rank(&out.Servers, `server`, `''`, `''`, `''`, `server <> ''`)
	rank(&out.Callers, `''`, `''`, `user_name`, `case when user_name = '' then agent else '' end`, `true`)
	rank(&out.Clients, `''`, `''`, `''`, `agent`, `true`)
	return &out, g.Wait()
}

// callFilter 是查调用日志的条件，对应 callWhere 里的参数。没有查看权限的人只能看自己的。
func (c *console) callFilter(ctx context.Context, u *user, r *http.Request) ([]any, error) {
	q := r.URL.Query()
	if ok, err := c.allowed(ctx, u, viewer); err != nil {
		return nil, err
	} else if !ok {
		q.Set("user", u.Name)
	}
	return []any{q.Get("user"), q.Get("server"), q.Get("tool"), q.Get("outcome"), q.Get("agent")}, nil
}

const callWhere = `($3 = '' or user_name = $3) and ($4 = '' or server = $4) and ($5 = '' or tool = $5) and ($6 = '' or outcome = any(string_to_array($6, ','))) and ($7 = '' or agent = $7 or $7 = any(via))`

type callRow struct {
	ID       int64     `json:"id"`
	At       time.Time `json:"at"`
	UserName string    `json:"user"`
	Agent    string    `json:"agent"`
	Via      []string  `json:"via"` // 在这个智能体之前，还经过了哪些
	Server   string    `json:"server"`
	Tool     string    `json:"tool"`
	Write    bool      `json:"write"`
	Outcome  string    `json:"outcome"`
	Detail   string    `json:"detail"`
	MS       int       `json:"ms"`
	Version  *int      `json:"version"` // MCP Server 的第几个版本。查找工具这类不属于哪个 MCP Server 的，没有版本
	Trace    string    `json:"trace"`
}

// calls 查调用日志，每次100条。span 为空时不限时间。
func (c *console) calls(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
	args, err := c.callFilter(ctx, u, r)
	if err != nil {
		return nil, err
	}
	var since time.Time
	if r.URL.Query().Get("span") != "" {
		since = spanOf(r)[0]
	}
	return store.All[callRow](ctx, c.DB, `select * from calls where ($1 = 0 or id < $1) and at >= $2 and `+callWhere+` order by id desc limit 100`, append([]any{before(r), since}, args...)...)
}

// callTrend 是同样条件下的趋势。
func (c *console) callTrend(ctx context.Context, u *user, r *http.Request, _ none) (any, error) {
	args, err := c.callFilter(ctx, u, r)
	if err != nil {
		return nil, err
	}
	return c.trend(ctx, spanOf(r), callWhere, args...)
}
