package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/store"
)

// Server 是一个 MCP Server：从各个服务里挑一些工具，放在一个地址下给智能体用。
type Server struct {
	ID           int64      `json:"id"`
	Slug         string     `json:"slug"`
	Title        string     `json:"title"`
	Instructions string     `json:"instructions"` // 告诉模型这组工具怎么用
	Owners       []string   `json:"owners"`       // 负责人，可以修改和发布这个 MCP Server
	Follows      *int64     `json:"follows"`      // 跟随的服务，它新增的工具会自动加进来
	CreatedBy    string     `json:"createdBy"`
	CreatedAt    time.Time  `json:"createdAt"`
	Tools        int        `json:"tools"`
	Versions     int        `json:"versions"` // 发布过几个版本
	Live         int        `json:"live"`     // 线上是第几个版本，0 表示没有上线
	LiveBy       *string    `json:"liveBy"`
	LiveAt       *time.Time `json:"liveAt"`
	Changed      bool       `json:"changed"` // 有变更还没发布。下线的不算，那是有意为之
}

// configKey 是一个 MCP Server 当前配置的摘要。和发布时记下的一样，内容就一定没变，不用把工具都读出来比较。
const configKey = `md5(v.instructions || coalesce((select string_agg(row(st.tool_id, st.alias, st.description, st.fixed, st.confirm, st.projection, st.mask,
	st.rate_per_min, st.timeout_ms, t.name, t.live_id, s.protocol)::text, ',' order by st.tool_id) from server_tools st join tools t on t.id = st.tool_id join sources s on s.id = t.source_id
	where st.server_id = v.id and t.live_id is not null and t.removed_at is null), ''))`

const serverColumns = `v.id, v.slug, v.title, v.instructions, v.owners, v.follows, v.created_by, v.created_at, (select count(*) from server_tools st where st.server_id = v.id) as tools,
	coalesce((select max(number) from versions where server_id = v.id), 0) as versions, coalesce(l.number, 0) as live, v.live_by, v.live_at,
	case when l.id is not null then l.key <> ` + configKey + ` else not exists (select 1 from versions where server_id = v.id) and
		exists (select 1 from server_tools st join tools t on t.id = st.tool_id where st.server_id = v.id and t.live_id is not null and t.removed_at is null) end as changed
	from servers v left join versions l on l.id = v.live_id`

// Reserved 是网关自己的网页用掉的路径，不能拿来当 MCP Server 的名字。
var Reserved = []string{"agents", "api", "console", "login", "logout", "connect", "confirm", "oauth", "assets", "metrics", "healthz", "readyz", gateway.DiscoverSlug}

// Servers 列出全部 MCP Server。
func (s *Service) Servers(ctx context.Context) ([]Server, error) {
	all, err := store.All[Server](ctx, s.db, `select `+serverColumns+` order by v.slug`)
	if err != nil {
		return nil, err
	}
	return all, s.settle(ctx, all)
}

// settle 核对看起来改过的 MCP Server。配置动过，内容不一定真的变了，例如改完又改了回去。
func (s *Service) settle(ctx context.Context, all []Server) error {
	var ids []int64
	for _, v := range all {
		if v.Changed && v.Live > 0 {
			ids = append(ids, v.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	next, err := s.composeAll(ctx, s.db, ids)
	if err != nil {
		return err
	}
	live, err := s.liveOf(ctx, ids)
	if err != nil {
		return err
	}
	for i, v := range all {
		if d := next[v.ID]; d != nil {
			all[i].Changed = hashOf(d.Server) != hashOf(live[v.ID])
		}
	}
	return nil
}

// ServerTool 是 MCP Server 里的一个工具，以及它在这里的设置。
type ServerTool struct {
	ToolID      int64                      `json:"toolId"`
	Alias       string                     `json:"alias"`       // 换个名字
	Description string                     `json:"description"` // 换个说明
	Fixed       map[string]json.RawMessage `json:"fixed"`       // 固定参数
	Confirm     string                     `json:"confirm"`     // 执行前怎么问用户
	Projection  bool                       `json:"projection"`  // 允许用 _fields 只取部分字段
	Mask        *gateway.Mask              `json:"mask"`        // 空表示用默认的隐藏规则
	RatePerMin  int                        `json:"ratePerMin"`
	TimeoutMs   int                        `json:"timeoutMs"`
}

// ServerDetail 是一个 MCP Server 和它的工具。
type ServerDetail struct {
	Server
	Items []ServerItem `json:"items"`
}

// ServerItem 在设置之外，带上工具本身的情况。
type ServerItem struct {
	ServerTool
	Name       string          `json:"name"`
	Source     string          `json:"source"`
	Protocol   string          `json:"protocol"`
	Write      bool            `json:"write"`
	Live       bool            `json:"live"`
	Pending    bool            `json:"pending"`
	Removed    bool            `json:"removed"`
	Original   string          `json:"original"` // 工具自己的说明
	Parameters json.RawMessage `json:"parameters"`
}

// Server 取出一个 MCP Server 和它的工具。
func (s *Service) Server(ctx context.Context, id int64) (*ServerDetail, error) {
	v, err := store.All[Server](ctx, s.db, `select `+serverColumns+` where v.id = $1`, id)
	if err != nil {
		return nil, err
	}
	if len(v) == 0 {
		return nil, store.Problemf(404, "该 MCP Server 不存在")
	}
	if err := s.settle(ctx, v); err != nil {
		return nil, err
	}
	d := &ServerDetail{Server: v[0]}
	d.Items, err = store.All[ServerItem](ctx, s.db, `select st.tool_id, st.alias, st.description, st.fixed, st.confirm, st.projection, st.mask, st.rate_per_min, st.timeout_ms,
		t.name, s.name as source, s.protocol, coalesce(l.write, p.write, r.write, true) as write, t.live_id is not null as live, p.id is not null as pending, t.removed_at is not null as removed,
		coalesce(l.description, p.description, r.description, '') as original, coalesce(l.input_schema, p.input_schema, r.input_schema, '{}') as parameters
		from server_tools st join tools t on t.id = st.tool_id join sources s on s.id = t.source_id
		left join revisions l on l.id = t.live_id left join revisions p on p.tool_id = t.id and p.status = 'pending'
		left join lateral (select description, write, input_schema from revisions where tool_id = t.id order by id desc limit 1) r on l.id is null and p.id is null -- 都被拒绝了，就用最近的一份
		where st.server_id = $1 order by s.name, t.name`, id)
	return d, err
}

// SaveServer 新建或修改一个 MCP Server。
func (s *Service) SaveServer(ctx context.Context, u *identity.User, in Server) (int64, error) {
	in.Slug, in.Title, in.Instructions, in.Owners = strings.TrimSpace(in.Slug), text(in.Title), text(in.Instructions), identity.CleanOwners(in.Owners)
	if in.ID == 0 {
		if err := need(u, identity.Editor); err != nil {
			return 0, err
		}
	}
	if slices.Contains(Reserved, strings.ToLower(in.Slug)) {
		return 0, store.Problemf(400, "名称%q为网关保留名称，请更换", in.Slug)
	}
	if !gateway.ValidSlug(in.Slug) {
		return 0, store.Problemf(400, "名称仅支持字母、数字、_ 和 -，最多64个字符")
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) (err error) {
		action := "修改 MCP Server"
		if in.ID == 0 {
			action = "创建 MCP Server"
			if !u.Is() { // 负责人能发布 MCP Server，所以只有管理员能指定
				in.Owners = []string{}
			}
			in.ID, err = store.Value[int64](ctx, tx, `insert into servers (slug, title, instructions, owners, follows, created_by) values ($1, $2, $3, $4, $5, $6) returning id`, in.Slug, in.Title, in.Instructions, in.Owners, in.Follows, u.Name)
		} else {
			old, err := editable(ctx, tx, u, in.ID)
			if err != nil {
				return err
			}
			if old.Slug != in.Slug { // 名字就是地址，智能体都按它连接，改了就全断了
				return store.Problemf(400, "MCP Server 的名称不可修改")
			}
			if !u.Is() {
				in.Owners = old.Owners
			}
			_, err = tx.Exec(ctx, `update servers set title = $2, instructions = $3, owners = $4, follows = $5 where id = $1`, in.ID, in.Title, in.Instructions, in.Owners, in.Follows)
			if err != nil {
				return store.Explain(err, "", "要同步的上游服务不存在，请刷新后重试")
			}
		}
		if err != nil {
			return store.Explain(err, fmt.Sprintf("名称%q已被使用", in.Slug), "要同步的上游服务不存在，请刷新后重试")
		}
		return store.Record(ctx, tx, u.Name, action, in.Slug, map[string]any{"title": in.Title, "instructions": in.Instructions, "owners": in.Owners})
	})
	return in.ID, err
}

// editable 锁住一个 MCP Server，并确认这个人可以改它。
func editable(ctx context.Context, tx pgx.Tx, u *identity.User, id int64) (target, error) {
	g, err := store.One[target](ctx, tx, `select slug, owners, live_id from servers where id = $1 for update`, id)
	if errors.Is(err, store.ErrNone) {
		return g, store.Problemf(404, "该 MCP Server 不存在")
	} else if err != nil {
		return g, err
	}
	return g, canEdit(u, g.Owners)
}

// DeleteServer 删掉一个 MCP Server 和它的全部版本。还在线上的不能删，免得正在用它的智能体突然断掉。
func (s *Service) DeleteServer(ctx context.Context, u *identity.User, id int64) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		g, err := editable(ctx, tx, u, id)
		if err != nil {
			return err
		}
		if g.LiveID != nil {
			return store.Problemf(409, "MCP Server %q 正在使用中，请先下线", g.Slug)
		}
		if _, err := tx.Exec(ctx, `delete from servers where id = $1`, id); err != nil {
			return err
		}
		return store.Record(ctx, tx, u.Name, "删除 MCP Server", g.Slug, nil)
	})
}

// SetTools 把一个 MCP Server 的工具整个换成这一组。
func (s *Service) SetTools(ctx context.Context, u *identity.User, id int64, tools []ServerTool) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		g, err := editable(ctx, tx, u, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from server_tools where server_id = $1`, id); err != nil {
			return err
		}
		for _, t := range tools {
			t.Alias, t.Description = strings.TrimSpace(t.Alias), text(t.Description)
			if t.Alias != "" && !gateway.ValidSlug(t.Alias) {
				return store.Problemf(400, "别名%q无效，仅支持字母、数字、_ 和 -，最多64个字符", t.Alias)
			}
			if t.Fixed == nil {
				t.Fixed = map[string]json.RawMessage{}
			}
			_, err := tx.Exec(ctx, `insert into server_tools (server_id, tool_id, alias, description, fixed, confirm, projection, mask, rate_per_min, timeout_ms) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
				id, t.ToolID, t.Alias, t.Description, t.Fixed, t.Confirm, t.Projection, t.Mask, t.RatePerMin, t.TimeoutMs)
			if err != nil {
				return store.Explain(err, "同一个工具不能重复添加", "部分工具已不存在，请刷新后重试")
			}
		}
		names, err := store.All[struct{ Name string }](ctx, tx, `select coalesce(nullif(st.alias, ''), t.name) as name from server_tools st join tools t on t.id = st.tool_id where st.server_id = $1 group by 1 having count(*) > 1`, id)
		if err != nil {
			return err
		}
		if len(names) > 0 {
			return store.Problemf(409, "工具名称%q重复，请修改其中一个的别名", names[0].Name)
		}
		return store.Record(ctx, tx, u.Name, "修改 MCP Server 的工具", g.Slug, map[string]any{"tools": len(tools)})
	})
}

// openGroup 给服务发现的服务建一个同名的 MCP Server，放进它的全部工具，让它的负责人只管审核和发布。
// 名称已被使用就算了，不影响添加服务。
func (s *Service) openGroup(ctx context.Context, tx pgx.Tx, actor string, in SourceInput) error {
	for _, name := range []string{in.Name, in.found.Key} {
		slug := strings.Trim(notSlug.ReplaceAllString(name, "-"), "-")
		if !gateway.ValidSlug(slug) || slices.Contains(Reserved, strings.ToLower(slug)) {
			continue
		}
		_, err := store.Value[int64](ctx, tx, `insert into servers (slug, title, owners, follows, created_by) values ($1, $2, $3, $4, $5) on conflict (slug) do nothing returning id`, slug, in.Name, in.Owners, in.ID, actor)
		if errors.Is(err, store.ErrNone) {
			return nil
		} else if err != nil {
			return err
		}
		all, err := store.All[struct{ ID int64 }](ctx, tx, `select id from tools where source_id = $1`, in.ID)
		if err != nil {
			return err
		}
		var ids []int64
		for _, t := range all {
			ids = append(ids, t.ID)
		}
		if err := follow(ctx, tx, in.ID, ids); err != nil {
			return err
		}
		return store.Record(ctx, tx, actor, "创建 MCP Server", slug, map[string]any{"title": in.Name, "owners": in.Owners, "follows": in.Name})
	}
	return nil
}

var notSlug = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// follow 把服务新增的工具放进跟随它的 MCP Server，设置和 Defaults 一样。和组里别的工具重名的不放，由人来处理。
func follow(ctx context.Context, tx pgx.Tx, source int64, tools []int64) error {
	if len(tools) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `insert into server_tools (server_id, tool_id, confirm, projection)
		select v.id, t.id, case when r.write then $3 else '' end, s.protocol not in ('mcp', 'mcp-ext')
		from servers v join sources s on s.id = v.follows join tools t on t.source_id = s.id
		join lateral (select write from revisions where tool_id = t.id order by id desc limit 1) r on true
		where s.id = $1 and t.id = any($2) and t.removed_at is null and not exists (select 1 from server_tools st join tools o on o.id = st.tool_id where st.server_id = v.id and coalesce(nullif(st.alias, ''), o.name) = t.name)
		on conflict do nothing`, source, tools, gateway.ConfirmClient)
	return err
}

// Defaults 是把工具加进 MCP Server 时的初始设置：会改数据的先问用户。
func Defaults(t Tool) ServerTool {
	d := ServerTool{ToolID: t.ID, Fixed: map[string]json.RawMessage{}, Projection: t.Protocol != "mcp" && t.Protocol != "mcp-ext"}
	if t.Write {
		d.Confirm = gateway.ConfirmClient
	}
	return d
}

// composed 是一个 MCP Server 按现在的配置拼出来的内容。
type composed struct {
	Server gateway.Server
	Left   []string // 没放进去的工具：没通过审核，或接口已经没了
	Key    string   // 见 configKey
}

func (s *Service) compose(ctx context.Context, db store.DB, id int64) (*composed, error) {
	all, err := s.composeAll(ctx, db, []int64{id})
	if err != nil {
		return nil, err
	}
	return all[id], nil
}

func (s *Service) composeAll(ctx context.Context, db store.DB, ids []int64) (map[int64]*composed, error) {
	heads, err := store.All[struct {
		ID                      int64
		Slug, Instructions, Key string
	}](ctx, db, `select v.id, v.slug, v.instructions, `+configKey+` as key from servers v where v.id = any($1)`, ids)
	if err != nil {
		return nil, err
	}
	out := map[int64]*composed{}
	for _, h := range heads {
		out[h.ID] = &composed{Server: gateway.Server{Slug: h.Slug, Instructions: h.Instructions, Tools: []gateway.Published{}}, Key: h.Key}
	}
	rows, err := store.All[struct {
		ServerID, SourceID     int64
		Name, Protocol, Key    string
		Alias, Override        string
		Live, Pending, Removed bool
		Description, Host      *string
		InputSchema, Binding   *json.RawMessage
		Fields                 []string
		Write                  *bool
		Fixed                  map[string]json.RawMessage
		Confirm                string
		Projection             bool
		Mask                   *gateway.Mask
		RatePerMin, TimeoutMs  int
	}](ctx, db, `select st.server_id, t.source_id, t.name, s.protocol, t.key, st.alias, st.description as override, t.live_id is not null as live, t.removed_at is not null as removed,
		exists (select 1 from revisions p where p.tool_id = t.id and p.status = 'pending') as pending, r.description, r.host, r.input_schema, r.binding, r.fields, r.write, st.fixed, st.confirm, st.projection, st.mask, st.rate_per_min, st.timeout_ms
		from server_tools st join tools t on t.id = st.tool_id join sources s on s.id = t.source_id left join revisions r on r.id = t.live_id where st.server_id = any($1) order by t.name, t.id`, ids)
	if err != nil {
		return nil, err
	}
	for _, t := range rows {
		d := out[t.ServerID]
		if d == nil { // 刚刚才加的 MCP Server
			continue
		}
		name := t.Name
		if t.Alias != "" {
			name = t.Alias
		}
		switch {
		case t.Removed:
			d.Left = append(d.Left, name+"：上游接口已移除")
			continue
		case !t.Live && t.Pending:
			d.Left = append(d.Left, name+"：待审核")
			continue
		case !t.Live:
			d.Left = append(d.Left, name+"：已驳回")
			continue
		}
		p := gateway.Published{
			Tool: gateway.Tool{Name: name, Description: *t.Description, InputSchema: *t.InputSchema, Write: *t.Write, Protocol: t.Protocol,
				Key: t.Key, Host: *t.Host, Source: fmt.Sprint(t.SourceID), Fields: t.Fields, Binding: *t.Binding},
			Confirm: t.Confirm, Select: t.Projection, Mask: t.Mask, RatePerMin: t.RatePerMin, TimeoutMs: t.TimeoutMs,
		}
		if t.Override != "" {
			p.Description = t.Override
		}
		if len(t.Fixed) > 0 {
			p.Fixed = t.Fixed
		}
		d.Server.Tools = append(d.Server.Tools, p)
	}
	for _, d := range out {
		slices.SortFunc(d.Server.Tools, byName(func(p gateway.Published) string { return p.Name }))
	}
	return out, nil
}
