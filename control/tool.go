package control

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/identity"
	"mcp-gateway/store"
)

// Revision 是工具的一个版本。
type Revision struct {
	ID          int64           `json:"id"`
	ToolID      int64           `json:"toolId"`
	Upstream    []byte          `json:"-"`
	Origin      string          `json:"origin"`      // import：接口定义变了；edit：人改的
	SourceText  string          `json:"sourceText"`  // 接口定义里原来的说明
	Description string          `json:"description"` // 给模型看的说明
	InputSchema json.RawMessage `json:"inputSchema"`
	Fields      []string        `json:"fields"`
	WriteGuess  bool            `json:"writeGuess"`
	Write       bool            `json:"write"`
	Host        string          `json:"host"`
	Binding     json.RawMessage `json:"-"`
	Status      string          `json:"status"`
	Findings    []Finding       `json:"findings"`
	Edits       int             `json:"edits"`
	EditedBy    string          `json:"editedBy"`
	CreatedAt   time.Time       `json:"createdAt"`
	ReviewedBy  *string         `json:"reviewedBy"`
	ReviewedAt  *time.Time      `json:"reviewedAt"`
	ReviewNote  string          `json:"reviewNote"`
}

const revisionColumns = `r.id, r.tool_id, r.upstream, r.origin, r.source_text, r.description, r.input_schema, r.fields, r.write_guess, r.write, r.host, r.binding,
	r.status, r.findings, r.edits, r.edited_by, r.created_at, r.reviewed_by, r.reviewed_at, r.review_note`

// Tool 是工具列表里的一行。
type Tool struct {
	ID          int64      `json:"id"`
	SourceID    int64      `json:"sourceId"`
	Source      string     `json:"source"`
	Protocol    string     `json:"protocol"`
	Key         string     `json:"key"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Write       bool       `json:"write"`
	Live        bool       `json:"live"`    // 有通过审核的版本
	Pending     *int64     `json:"pending"` // 待审核的版本
	RemovedAt   *time.Time `json:"removedAt"`
	Servers     []string   `json:"servers"` // 放在了哪些 MCP Server 里
}

// Tools 列出全部工具。
func (s *Service) Tools(ctx context.Context) ([]Tool, error) {
	return store.All[Tool](ctx, s.db, `select t.id, t.source_id, s.name as source, s.protocol, t.key, t.name, coalesce(l.description, p.description, r.description, '') as description, coalesce(l.write, p.write, r.write, true) as write,
		t.live_id is not null as live, p.id as pending, t.removed_at,
		array(select v.slug from server_tools st join servers v on v.id = st.server_id where st.tool_id = t.id order by v.slug) as servers
		from tools t join sources s on s.id = t.source_id left join revisions l on l.id = t.live_id left join revisions p on p.tool_id = t.id and p.status = 'pending'
		left join lateral (select description, write from revisions where tool_id = t.id order by id desc limit 1) r on l.id is null and p.id is null -- 都被拒绝了，就用最近的一份
		order by s.name, t.name`)
}

// Detail 是一个工具的全部信息。
type Detail struct {
	Tool
	Owners  []string   `json:"owners"`
	Current *Revision  `json:"current"` // 通过审核的版本
	Next    *Revision  `json:"next"`    // 待审核的版本
	Changes []string   `json:"changes"` // 待审核的比通过审核的改了什么
	History []Revision `json:"history"`
}

// Tool 取出一个工具的全部信息。
func (s *Service) Tool(ctx context.Context, id int64) (*Detail, error) {
	all, err := s.details(ctx, `t.id = $1`, id)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, store.Problemf(404, "该工具不存在")
	}
	d := &all[0]
	d.History, err = store.All[Revision](ctx, s.db, `select `+revisionColumns+` from revisions r where r.tool_id = $1 order by r.id desc limit 50`, id)
	return d, err
}

// Pending 列出全部待审核的工具。
func (s *Service) Pending(ctx context.Context) ([]Detail, error) {
	return s.details(ctx, `t.removed_at is null and exists (select 1 from revisions r where r.tool_id = t.id and r.status = 'pending')`)
}

func (s *Service) details(ctx context.Context, where string, args ...any) ([]Detail, error) {
	rows, err := store.All[struct {
		ID, SourceID                int64
		Source, Protocol, Key, Name string
		Owners                      []string
		LiveID                      *int64
		RemovedAt                   *time.Time
		Servers                     []string
	}](ctx, s.db, `select t.id, t.source_id, s.name as source, s.protocol, t.key, t.name, s.owners, t.live_id, t.removed_at,
		array(select v.slug from server_tools st join servers v on v.id = st.server_id where st.tool_id = t.id order by v.slug) as servers
		from tools t join sources s on s.id = t.source_id where `+where+` order by s.name, t.name`, args...)
	if err != nil {
		return nil, err
	}
	ids := []int64{}
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	revs, err := store.All[Revision](ctx, s.db, `select `+revisionColumns+` from revisions r join tools t on t.id = r.tool_id where t.id = any($1) and (r.id = t.live_id or r.status = 'pending')`, ids)
	if err != nil {
		return nil, err
	}
	byTool := map[int64][]*Revision{}
	for i := range revs {
		byTool[revs[i].ToolID] = append(byTool[revs[i].ToolID], &revs[i])
	}
	out := []Detail{}
	for _, r := range rows {
		d := Detail{Owners: r.Owners, Changes: []string{}, History: []Revision{},
			Tool: Tool{ID: r.ID, SourceID: r.SourceID, Source: r.Source, Protocol: r.Protocol, Key: r.Key, Name: r.Name, RemovedAt: r.RemovedAt, Servers: r.Servers, Live: r.LiveID != nil}}
		for _, v := range byTool[r.ID] {
			if v.Status == "pending" {
				d.Next, d.Pending = v, &v.ID
			} else {
				d.Current = v
			}
		}
		if show := d.Current; show != nil {
			d.Description, d.Write = show.Description, show.Write
			if d.Next != nil {
				d.Changes = revisionChanges(d.Current, d.Next)
			}
		} else if d.Next != nil {
			d.Description, d.Write = d.Next.Description, d.Next.Write
		}
		out = append(out, d)
	}
	return out, nil
}

// EditTool 改给模型看的说明和读写标记。改完要重新审核，线上的不受影响。
func (s *Service) EditTool(ctx context.Context, u *identity.User, id int64, description string, write bool) error {
	d, err := s.Tool(ctx, id)
	if err != nil {
		return err
	}
	if err := canEdit(u, d.Owners); err != nil {
		return err
	}
	base := d.Next
	if base == nil {
		base = d.Current
	}
	if base == nil {
		return store.Problemf(409, "该工具不可修改。上游接口变更后，可在「工具审核」中处理")
	}
	description = text(description)
	if description == base.Description && write == base.Write {
		return nil
	}
	others, err := s.otherTools(ctx, s.db, d.SourceID)
	if err != nil {
		return err
	}
	findings := scan(description, base.InputSchema, base.Host, others)
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		if d.Next != nil {
			tag, err := tx.Exec(ctx, `update revisions set description = $3, write = $4, findings = $5, edits = edits + 1, edited_by = $6 where id = $1 and edits = $2 and status = 'pending'`,
				base.ID, base.Edits, description, write, findings, u.Name)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return store.Problemf(409, "该工具已被他人修改，请刷新后重试")
			}
		} else if _, err := tx.Exec(ctx, `insert into revisions (tool_id, upstream, origin, source_text, description, input_schema, fields, write_guess, write, host, binding, findings, edited_by)
			select tool_id, upstream, 'edit', source_text, $2, input_schema, fields, write_guess, $3, host, binding, $4, $5 from revisions where id = $1`,
			base.ID, description, write, findings, u.Name); err != nil {
			return store.Explain(err, "该工具已被他人修改，请刷新后重试", "")
		}
		return store.Record(ctx, tx, u.Name, "修改工具", d.Source+"/"+d.Name, map[string]any{"description": description, "write": write})
	})
}

// Decision 是对一个待审核版本的决定。
type Decision struct {
	Revision int64  `json:"revision"`
	Edits    int    `json:"edits"` // 审核时看到的是第几次修改之后的内容
	Approve  bool   `json:"approve"`
	Note     string `json:"note"`
	Force    bool   `json:"force"` // 安全检查有拦截项，管理员看过之后仍要放行
}

// Review 通过或拒绝一个版本。通过之后还要发布才会上线。
func (s *Service) Review(ctx context.Context, u *identity.User, in Decision) error {
	in.Note = text(in.Note)
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		r, err := store.One[struct {
			ToolID              int64
			Name, Source        string
			Owners              []string
			Status, Description string
			Edits               int
			EditedBy            string
			Findings            []Finding
			Removed             bool
		}](ctx, tx, `select r.tool_id, t.name, s.name as source, s.owners, r.status, r.description, r.edits, r.edited_by, r.findings, t.removed_at is not null as removed
			from revisions r join tools t on t.id = r.tool_id join sources s on s.id = t.source_id where r.id = $1 for update of r`, in.Revision)
		if errors.Is(err, store.ErrNone) {
			return store.Problemf(404, "该版本不存在")
		} else if err != nil {
			return err
		}
		if err := canApprove(u, r.Owners); err != nil {
			return err
		}
		if r.Status != "pending" || r.Removed || r.Edits != in.Edits {
			return store.Problemf(409, "%q已更新，请刷新后重新审核", r.Name)
		}
		status, action := "rejected", "驳回"
		if in.Approve {
			status, action = "approved", "审核通过"
			if r.Description == "" {
				return store.Problemf(400, "%q缺少描述，请填写后再通过", r.Name)
			}
			if s.TwoPerson && r.EditedBy == u.Name {
				return store.Problemf(403, "%q由你提交，需由他人审核", r.Name)
			}
			if slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.Level == block }) {
				if !in.Force || in.Note == "" || !u.Is() {
					return store.Problemf(409, "%q存在高风险项，需由管理员填写理由后通过", r.Name)
				}
				action = "强制通过（存在高风险项）"
			}
		}
		if _, err := tx.Exec(ctx, `update revisions set status = $2, reviewed_by = $3, reviewed_at = now(), review_note = $4 where id = $1`, in.Revision, status, u.Name, in.Note); err != nil {
			return err
		}
		if in.Approve {
			if _, err := tx.Exec(ctx, `update tools set live_id = $2 where id = $1`, r.ToolID, in.Revision); err != nil {
				return err
			}
		}
		return store.Record(ctx, tx, u.Name, action, r.Source+"/"+r.Name, map[string]any{"revision": in.Revision, "note": in.Note})
	})
}
