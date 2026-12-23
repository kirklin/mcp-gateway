package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/store"
)

// 每个 MCP Server 有自己的版本，由负责人自己发布和回滚，互不影响：一个 MCP Server 有问题，不耽误别的上线。

// Live 是线上的全部 MCP Server。have 是调用方已经有的内容，其中没变的直接沿用，不再从数据库读。
func (s *Service) Live(ctx context.Context, have gateway.Release) (gateway.Release, error) {
	old, ids := map[int64]gateway.Server{}, []int64{}
	for _, v := range have.Servers {
		old[v.ID], ids = v, append(ids, v.ID)
	}
	// 编号和内容要在同一条语句里读，不然中间有人发布，两边就对不上了。
	rows, err := store.All[struct {
		Version    int64
		ID, Number *int64
		Content    *json.RawMessage
	}](ctx, s.db, `select (select coalesce(max(id), 0) from rollouts) as version, v.id, v.number, case when v.id <> all($1) then v.content end as content
		from (values (1)) one left join (servers s join versions v on v.id = s.live_id) on true order by s.slug`, ids)
	if err != nil {
		return gateway.Release{}, err
	}
	r := gateway.Release{Version: strconv.FormatInt(rows[0].Version, 10), Servers: []gateway.Server{}}
	for _, row := range rows {
		if row.ID == nil { // 一个上线的都没有
			break
		}
		v := old[*row.ID]
		if row.Content != nil {
			if v, err = decodeVersion(*row.ID, int(*row.Number), *row.Content); err != nil {
				return r, err
			}
		}
		r.Servers = append(r.Servers, v)
	}
	return r, nil
}

func decodeVersion(id int64, number int, content []byte) (v gateway.Server, err error) {
	err = json.Unmarshal(content, &v)
	v.ID, v.Version = id, number
	return v, err
}

// Change 是换版本之后会变的一处。
type Change struct {
	Tool    string   `json:"tool"` // 空表示整个 MCP Server
	Kind    string   `json:"kind"` // added、removed 或 changed
	Write   bool     `json:"write"`
	Details []string `json:"details"`
}

var kindText = map[string]string{"added": "新增", "removed": "移除", "changed": "修改"}

// String 把一处变更写成一行，记在审计日志里。
func (c Change) String() string {
	s := kindText[c.Kind] + " " + c.Tool
	if c.Tool == "" {
		s = "MCP Server"
	}
	if len(c.Details) > 0 {
		s += "：" + strings.Join(c.Details, "；")
	}
	return s
}

// Plan 是一个 MCP Server 如果现在发布，会发生什么。
type Plan struct {
	Hash    string   `json:"hash"` // 内容的摘要。发布时带上它，保证发出去的就是看到的
	Changes []Change `json:"changes"`
	Left    []string `json:"left"`    // 没放进去的工具和原因
	Problem string   `json:"problem"` // 不能发布的原因
	Foreign []string `json:"foreign"` // 这个人不能自己发布的工具，见 foreign
}

// Plan 算出一个 MCP Server 现在发布会有哪些变化。
func (s *Service) Plan(ctx context.Context, u *identity.User, id int64) (*Plan, error) {
	g, err := group(ctx, s.db, id, false)
	if err != nil {
		return nil, err
	}
	next, err := s.compose(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	owners, err := sourceOwners(ctx, s.db)
	return s.plan(u, owners, g.live, next), err
}

func (s *Service) plan(u *identity.User, owners map[string][]string, live gateway.Server, next *composed) *Plan {
	p := &Plan{Hash: hashOf(next.Server), Changes: compare(live, next.Server), Left: list(next.Left), Foreign: foreign(u, owners, live, next.Server)}
	if len(next.Server.Tools) == 0 {
		p.Problem = "MCP Server 中暂无可用的工具"
	} else if err := s.Check(next.Server); err != nil {
		p.Problem = err.Error()
	}
	return p
}

// Unpublished 是一个有变更待发布的 MCP Server。
type Unpublished struct {
	Server
	Plan
}

// Unpublished 列出全部有变更待发布的 MCP Server，以及各自会有哪些变化。
func (s *Service) Unpublished(ctx context.Context, u *identity.User) ([]Unpublished, error) {
	all, err := s.Servers(ctx)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(v Server) bool { return !v.Changed })
	ids := make([]int64, len(all))
	for i, v := range all {
		ids[i] = v.ID
	}
	next, err := s.composeAll(ctx, s.db, ids)
	if err != nil {
		return nil, err
	}
	live, err := s.liveOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	owners, err := sourceOwners(ctx, s.db)
	if err != nil {
		return nil, err
	}
	out := []Unpublished{}
	for _, v := range all {
		if next[v.ID] != nil {
			out = append(out, Unpublished{v, *s.plan(u, owners, live[v.ID], next[v.ID])})
		}
	}
	return out, nil
}

// liveOf 读出这些 MCP Server 线上的内容，没上线的不在里面。
func (s *Service) liveOf(ctx context.Context, ids []int64) (map[int64]gateway.Server, error) {
	rows, err := store.All[struct {
		ServerID, ID int64
		Number       int
		Content      json.RawMessage
	}](ctx, s.db, `select v.server_id, v.id, v.number, v.content from versions v join servers s on s.live_id = v.id where s.id = any($1)`, ids)
	if err != nil {
		return nil, err
	}
	out := map[int64]gateway.Server{}
	for _, r := range rows {
		if out[r.ServerID], err = decodeVersion(r.ID, r.Number, r.Content); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func hashOf(v gateway.Server) string {
	v.ID, v.Version = 0, 0
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// target 是要换版本的 MCP Server。
type target struct {
	Slug   string
	Owners []string
	LiveID *int64

	live gateway.Server // 线上的内容，没上线就是空的
}

// group 取出一个 MCP Server 和它线上的内容。lock 表示接下来要改它。
func group(ctx context.Context, db store.DB, id int64, lock bool) (g target, err error) {
	sql := `select slug, owners, live_id from servers where id = $1`
	if lock {
		// 换版本要一个一个来：rollouts 的编号得和提交的顺序一致，否则别的副本会以为没有变化。
		// 这样连点两下，也不会发布出两个一样的版本。
		if _, err := db.Exec(ctx, `select pg_advisory_xact_lock(7203453)`); err != nil {
			return g, err
		}
		sql += ` for update`
	}
	g, err = store.One[target](ctx, db, sql, id)
	if errors.Is(err, store.ErrNone) {
		return g, store.Problemf(404, "该 MCP Server 不存在")
	} else if err != nil {
		return g, err
	}
	if g.LiveID != nil {
		g.live, err = version(ctx, db, `id = $1`, *g.LiveID)
	}
	return g, err
}

func version(ctx context.Context, db store.DB, where string, args ...any) (gateway.Server, error) {
	row, err := store.One[struct {
		ID      int64
		Number  int
		Content json.RawMessage
	}](ctx, db, `select id, number, content from versions where `+where, args...)
	if errors.Is(err, store.ErrNone) {
		return gateway.Server{}, store.Problemf(404, "该版本不存在")
	} else if err != nil {
		return gateway.Server{}, err
	}
	return decodeVersion(row.ID, row.Number, row.Content)
}

func canPublish(u *identity.User, owners []string) error {
	if u.Is() || u.Owns(owners) {
		return nil
	}
	return store.Problemf(403, "仅管理员和 MCP Server 负责人可以发布、回滚和下线")
}

// sourceOwners 是每个服务的负责人，按工具里记的服务编号来查。
func sourceOwners(ctx context.Context, db store.DB) (map[string][]string, error) {
	rows, err := store.All[struct {
		ID     int64
		Owners []string
	}](ctx, db, `select id, owners from sources`)
	out := map[string][]string{}
	for _, r := range rows {
		out[fmt.Sprint(r.ID)] = r.Owners
	}
	return out, err
}

// foreign 列出一个人不能自己发布的工具：来自别人负责的服务，而且是新放出来的，或者改了确认、隐藏这些限制。
//
// MCP Server 的负责人能决定自己的工具怎么给人用，但不能替别人决定，所以这样的变更要由管理员发布。
func foreign(u *identity.User, owners map[string][]string, now, next gateway.Server) []string {
	out := []string{}
	if u.Is() {
		return out
	}
	limits := func(p gateway.Published) string {
		raw, _ := json.Marshal([]any{p.Source, p.Key, p.Fixed, p.Confirm, p.Mask, p.RatePerMin})
		return string(raw)
	}
	was := map[string]bool{}
	for _, t := range now.Tools {
		was[limits(t)] = true
	}
	for _, t := range next.Tools {
		if !was[limits(t)] && !u.Owns(owners[t.Source]) {
			out = append(out, t.Name)
		}
	}
	return out
}

// Publish 发布一个 MCP Server 现在的配置，返回新版本是第几个。
// hash 是预览时看到的摘要，对不上说明内容又变了，要重新看。
func (s *Service) Publish(ctx context.Context, u *identity.User, id int64, hash, note string) (number int, err error) {
	err = s.db.Tx(ctx, func(tx pgx.Tx) error {
		g, err := group(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if err := canPublish(u, g.Owners); err != nil {
			return err
		}
		next, err := s.compose(ctx, tx, id)
		if err != nil {
			return err
		}
		if hashOf(next.Server) != hash {
			return store.Problemf(409, "配置已更新，请重新确认后发布")
		}
		if g.LiveID != nil && hashOf(g.live) == hash {
			return store.Problemf(409, "暂无待发布的变更")
		}
		if len(next.Server.Tools) == 0 {
			return store.Problemf(422, "发布失败，MCP Server 中暂无可用的工具")
		}
		if err := s.Check(next.Server); err != nil {
			return store.Problemf(422, "发布失败，部分工具不可用：%v", err)
		}
		content, err := json.Marshal(next.Server)
		if err != nil {
			return err
		}
		row, err := store.One[struct {
			ID     int64
			Number int
		}](ctx, tx, `insert into versions (server_id, number, content, key, note, created_by)
			select $1, coalesce(max(number), 0) + 1, $2, $3, $4, $5 from versions where server_id = $1 returning id, number`, id, json.RawMessage(content), next.Key, text(note), u.Name)
		if err != nil {
			return err
		}
		number = row.Number
		next.Server.ID, next.Server.Version = row.ID, row.Number
		return s.activate(ctx, tx, u, id, g, &next.Server, "publish", text(note), next.Left)
	})
	return number, err
}

// Rollback 换回一个 MCP Server 以前发布过的版本，几秒内生效。
func (s *Service) Rollback(ctx context.Context, u *identity.User, id int64, number int) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		g, err := group(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if err := canPublish(u, g.Owners); err != nil {
			return err
		}
		next, err := version(ctx, tx, `server_id = $1 and number = $2`, id, number)
		if err != nil {
			return err
		}
		if g.LiveID != nil && *g.LiveID == next.ID {
			return store.Problemf(409, "该版本已在线上")
		}
		if err := s.Check(next); err != nil {
			return store.Problemf(422, "回滚失败，该版本的部分工具不可用：%v", err)
		}
		return s.activate(ctx, tx, u, id, g, &next, "rollback", "", nil)
	})
}

// Offline 让一个 MCP Server 下线。它的版本都还在，之后可以再换回来。
func (s *Service) Offline(ctx context.Context, u *identity.User, id int64) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		g, err := group(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if err := canPublish(u, g.Owners); err != nil {
			return err
		}
		if g.LiveID == nil {
			return store.Problemf(409, "该 MCP Server 未上线")
		}
		return s.activate(ctx, tx, u, id, g, nil, "offline", "", nil)
	})
}

var actionText = map[string]string{"publish": "发布", "rollback": "回滚", "offline": "下线"}

// activate 换上一个版本，next 为空表示下线。
func (s *Service) activate(ctx context.Context, tx pgx.Tx, u *identity.User, id int64, g target, next *gateway.Server, action, note string, left []string) error {
	name, detail := g.Slug, map[string]any{}
	var live *int64
	var number *int
	if next != nil {
		owners, err := sourceOwners(ctx, tx)
		if err != nil {
			return err
		}
		for _, t := range next.Tools {
			if _, ok := owners[t.Source]; !ok { // 只有回滚时才会遇到
				return store.Problemf(422, "该版本中工具%q所属的上游服务已删除，不可用", t.Name)
			}
		}
		if names := foreign(u, owners, g.live, *next); len(names) > 0 {
			return store.Problemf(403, "工具%s所属的上游服务由他人负责，请联系管理员%s", quoted(names), actionText[action])
		}
		live, number = &next.ID, &next.Version
		name = fmt.Sprintf("%s 版本%d", g.Slug, next.Version)
		lines := []string{}
		for _, c := range compare(g.live, *next) {
			lines = append(lines, c.String())
		}
		detail["note"], detail["changes"], detail["left"] = note, lines, list(left)
	}
	if _, err := tx.Exec(ctx, `update servers set live_id = $2, live_by = $3, live_at = now() where id = $1`, id, live, u.Name); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into rollouts (server_id, server, action, number, note, actor) values ($1, $2, $3, $4, $5, $6)`, id, g.Slug, action, number, note, u.Name); err != nil {
		return err
	}
	if err := store.Record(ctx, tx, u.Name, actionText[action], name, detail); err != nil {
		return err
	}
	return store.Notify(ctx, tx, store.ReleaseChanged)
}

func quoted(names []string) string {
	s := make([]string, len(names))
	for i, n := range names {
		s[i] = strconv.Quote(n)
	}
	return strings.Join(s, "、")
}

// Version 是一个 MCP Server 发布过的一个版本。
type Version struct {
	Number    int       `json:"number"`
	Note      string    `json:"note"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
	Tools     int       `json:"tools"`
	Live      bool      `json:"live"`
}

// Versions 列出一个 MCP Server 最近发布过的版本。
func (s *Service) Versions(ctx context.Context, id int64) ([]Version, error) {
	return store.All[Version](ctx, s.db, `select v.number, v.note, v.created_by, v.created_at, json_array_length(v.content->'tools') as tools, v.id is not distinct from s.live_id as live
		from versions v join servers s on s.id = v.server_id where s.id = $1 order by v.number desc limit 100`, id)
}

// CompareVersion 说明从线上版本换到某个旧版本，会有哪些变化。
func (s *Service) CompareVersion(ctx context.Context, id int64, number int) ([]Change, error) {
	g, err := group(ctx, s.db, id, false)
	if err != nil {
		return nil, err
	}
	then, err := version(ctx, s.db, `server_id = $1 and number = $2`, id, number)
	if err != nil {
		return nil, err
	}
	return compare(g.live, then), nil
}

// Rollout 是线上的一次变化：发布、回滚或下线。
type Rollout struct {
	ID       int64     `json:"id"`
	At       time.Time `json:"at"`
	ServerID *int64    `json:"serverId"` // MCP Server 已经删掉的话，就是空的
	Server   string    `json:"server"`
	Action   string    `json:"action"`
	Number   *int      `json:"number"`
	Note     string    `json:"note"`
	Actor    string    `json:"actor"`
}

// Rollouts 按时间倒序列出线上的变化。before 用来翻页，0 表示从最新的开始。
func (s *Service) Rollouts(ctx context.Context, before int64) ([]Rollout, error) {
	return store.All[Rollout](ctx, s.db, `select id, at, server_id, server, action, number, note, actor from rollouts where $1 = 0 or id < $1 order by id desc limit 100`, before)
}

// compare 列出一个 MCP Server 两个版本的区别。old 是空的，表示原来没有上线。
func compare(old, now gateway.Server) []Change {
	out := []Change{}
	if old.Slug != "" && old.Instructions != now.Instructions {
		out = append(out, Change{Kind: "changed", Details: []string{"使用说明已变更"}})
	}
	find := func(list []gateway.Published, name string) *gateway.Published {
		if i := slices.IndexFunc(list, func(p gateway.Published) bool { return p.Name == name }); i >= 0 {
			return &list[i]
		}
		return nil
	}
	for _, t := range old.Tools {
		if find(now.Tools, t.Name) == nil {
			out = append(out, Change{t.Name, "removed", t.Write, []string{}})
		}
	}
	for _, t := range now.Tools {
		prev := find(old.Tools, t.Name)
		if prev == nil {
			out = append(out, Change{t.Name, "added", t.Write, unasked(&t)})
		} else if d := toolChanges(prev, &t); len(d) > 0 {
			out = append(out, Change{t.Name, "changed", t.Write, d})
		}
	}
	return out
}

// unasked 提醒发布的人：这个工具会改数据，执行前却不问用户。
func unasked(p *gateway.Published) []string {
	if p.Write && p.Confirm == "" {
		return []string{"调用前不会请求用户确认"}
	}
	return []string{}
}

func toolChanges(old, now *gateway.Published) []string {
	x, _ := json.Marshal(old)
	y, _ := json.Marshal(now)
	if string(x) == string(y) {
		return nil
	}
	view := func(p *gateway.Published) *Revision {
		return &Revision{SourceText: p.Description, Description: p.Description, InputSchema: p.InputSchema, Fields: p.Fields, Write: p.Write, Host: p.Host, Binding: p.Binding}
	}
	out := revisionChanges(view(old), view(now))
	if !old.Write { // 原来只读的工具不用确认，变成会改数据之后，设置不会自己跟着变
		out = append(out, unasked(now)...)
	}
	if old.Source != now.Source || old.Key != now.Key {
		out = append(out, "上游接口改为 "+now.Key)
	}
	confirm := map[string]string{"": "无需确认", gateway.ConfirmClient: "客户端确认（elicitation）", gateway.ConfirmPage: "网页确认"}
	if old.Confirm != now.Confirm {
		out = append(out, "调用前确认由「"+confirm[old.Confirm]+"」改为「"+confirm[now.Confirm]+"」")
	}
	for _, c := range []struct {
		what string
		a, b any
	}{{"固定参数", old.Fixed, now.Fixed}, {"响应脱敏", old.Mask, now.Mask}, {"字段筛选", old.Select, now.Select}, {"限流", old.RatePerMin, now.RatePerMin}, {"超时时间", old.TimeoutMs, now.TimeoutMs}} {
		p, _ := json.Marshal(c.a)
		q, _ := json.Marshal(c.b)
		if string(p) != string(q) {
			out = append(out, c.what+"已变更")
		}
	}
	return out
}
