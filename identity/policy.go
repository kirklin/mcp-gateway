package identity

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

// Policy 是一条访问策略：谁，通过哪个 agent，对哪些工具，能或不能做什么。
type Policy struct {
	ID        int64     `json:"id"`
	Subject   string    `json:"subject"` // *、user:名字、role:角色，或 agent：智能体以机器身份调用，没有用户
	Agent     string    `json:"agent"`   // @ 开头的是注册过的智能体；其他的名字是自称的，只能让规则更窄，不能单独作为放行的理由
	Server    string    `json:"server"`
	Tool      string    `json:"tool"`
	Access    string    `json:"access"` // all、read 或 write
	Effect    string    `json:"effect"` // allow 或 deny
	Note      string    `json:"note"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
}

// Decide 算出能不能用，以及是哪条规则定的。有一条拒绝就拒绝；一条放行的都没有，也拒绝。
func Decide(rules []Policy, c gateway.Caller, server, tool string, write bool) (allowed bool, by *Policy) {
	if c.Servers != nil && !slices.Contains(c.Servers, server) { // 令牌本身就限定了 server
		return false, nil
	}
	for i := range rules {
		p := &rules[i]
		if !p.about(c) || !p.covers(server, tool, write) {
			continue
		}
		if p.Effect != "allow" {
			return false, p
		}
		if by == nil {
			by = p
		}
	}
	return by != nil, by
}

// about 报告规则说的是不是这个调用方。
func (p *Policy) about(c gateway.Caller) bool {
	kind, name, _ := strings.Cut(p.Subject, ":")
	allow := p.Effect == "allow"
	switch kind {
	case "*":
		if allow && c.Alone() { // 允许所有用户用，说的是人。独立运行的智能体要专门写一条
			return false
		}
	case "agent":
		if !c.Alone() {
			return false
		}
	case "user":
		if name != c.User {
			return false
		}
	case "role":
		if !slices.Contains(c.Roles, name) {
			return false
		}
	default:
		return false
	}
	// 允许时只看直接来调用的那个；禁止时，中间经过了谁都算，不然换个智能体转一手就绕过去了。
	return glob(p.Agent, c.Agent) || !allow && slices.ContainsFunc(c.Via, func(name string) bool { return glob(p.Agent, name) })
}

// covers 报告规则管不管这个工具。
func (p *Policy) covers(server, tool string, write bool) bool {
	return (p.Access == "all" || (p.Access == "write") == write) && glob(p.Server, server) && glob(p.Tool, tool)
}

// glob 做通配匹配：* 是任意几个字符，? 是一个字符。
func glob(pattern, s string) bool {
	p, t := []rune(pattern), []rune(s)
	i, j, star, mark := 0, 0, -1, 0
	for j < len(t) {
		switch {
		case i < len(p) && p[i] == '*':
			star, mark = i, j
			i++
		case i < len(p) && (p[i] == '?' || p[i] == t[j]):
			i++
			j++
		case star >= 0: // 退回上一个 *，让它多吃一个字符
			mark++
			i, j = star+1, mark
		default:
			return false
		}
	}
	for i < len(p) && p[i] == '*' {
		i++
	}
	return i == len(p)
}

// Allow 给网关核心用。先挑出和这个调用方有关的规则，再逐个工具核对。
func (s *Service) Allow(c gateway.Caller) func(server string, t gateway.Published) bool {
	var rules []Policy
	for _, p := range *s.policies.Load() {
		if p.about(c) {
			rules = append(rules, p)
		}
	}
	return func(server string, t gateway.Published) bool {
		ok, _ := Decide(rules, c, server, t.Name, t.Write)
		return ok
	}
}

// SetPolicies 换上一组新规则，立即生效。
func (s *Service) SetPolicies(rules []Policy) { s.policies.Store(&rules) }

// Policies 从库里读出全部规则。
func (s *Service) Policies(ctx context.Context) ([]Policy, error) {
	return store.All[Policy](ctx, s.db, `select * from policies order by id`)
}

// AddPolicy 加一条规则。
func (s *Service) AddPolicy(ctx context.Context, actor string, p Policy) (int64, error) {
	kind, name, _ := strings.Cut(strings.TrimSpace(p.Subject), ":")
	name = strings.TrimSpace(name)
	if kind == "user" {
		name = strings.ToLower(name)
	}
	switch {
	case kind == "*" && name == "":
		p.Subject = "*"
	case kind == "agent" && name == "":
		p.Subject = "agent"
	case (kind == "user" || kind == "role") && name != "":
		p.Subject = kind + ":" + name
	default:
		return 0, store.Problemf(400, "请选择策略主体：所有用户、指定用户、指定角色或智能体（机器身份）")
	}
	for _, v := range []*string{&p.Agent, &p.Server, &p.Tool} {
		if *v = strings.TrimSpace(*v); *v == "" {
			*v = "*"
		}
	}
	if p.Subject == "agent" {
		if p.Agent == "*" {
			p.Agent = "@*"
		} else if !strings.HasPrefix(p.Agent, "@") {
			return 0, store.Problemf(400, "仅已注册的智能体支持机器身份，请填写 @名称")
		}
	}
	if id, ok := strings.CutPrefix(p.Agent, "@"); ok && !strings.ContainsAny(id, "*?") { // 多半是打错了
		if found, err := store.Value[bool](ctx, s.db, `select exists (select 1 from agents where id = $1)`, id); err != nil {
			return 0, err
		} else if !found {
			return 0, store.Problemf(400, "智能体%q不存在", id)
		}
	}
	if !slices.Contains([]string{"all", "read", "write"}, p.Access) || p.Effect != "allow" && p.Effect != "deny" {
		return 0, store.Problemf(400, "策略的读写类型或效果无效")
	}
	var id int64
	err := s.db.Tx(ctx, func(tx pgx.Tx) (err error) {
		id, err = store.Value[int64](ctx, tx, `insert into policies (subject, agent, server, tool, access, effect, note, created_by) values ($1, $2, $3, $4, $5, $6, $7, $8) returning id`,
			p.Subject, p.Agent, p.Server, p.Tool, p.Access, p.Effect, p.Note, actor)
		if err != nil {
			return err
		}
		if err := store.Record(ctx, tx, actor, "创建访问策略", subjectName(p.Subject), p); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.ConfigChanged)
	})
	return id, err
}

// subjectName 是规则的对象在审计日志里的写法。
func subjectName(s string) string {
	switch kind, name, _ := strings.Cut(s, ":"); kind {
	case "*":
		return "所有用户"
	case "agent":
		return "智能体（机器身份）"
	case "role":
		return "角色 " + name
	default:
		return name
	}
}

// DeletePolicy 删一条规则。
func (s *Service) DeletePolicy(ctx context.Context, actor string, id int64) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		p, err := store.One[Policy](ctx, tx, `delete from policies where id = $1 returning *`, id)
		if err != nil {
			return store.Problemf(404, "该策略不存在")
		}
		if err := store.Record(ctx, tx, actor, "删除访问策略", subjectName(p.Subject), p); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.ConfigChanged)
	})
}

// CallerFor 拼出某个人通过某个 agent 来的样子，用来试算规则。不填用户，就是已注册的智能体以机器身份调用。
func (s *Service) CallerFor(ctx context.Context, user, agent string) (gateway.Caller, error) {
	agent = strings.TrimSpace(agent)
	if strings.HasPrefix(agent, "@") {
		if _, err := s.registered(ctx, []string{agent}); err != nil {
			return gateway.Caller{}, err
		}
	}
	if strings.TrimSpace(user) == "" {
		if !strings.HasPrefix(agent, "@") {
			return gateway.Caller{}, store.Problemf(400, "请填写用户，或已注册的智能体（@名称）")
		}
		return gateway.Caller{User: agent, Agent: agent}, nil
	}
	u, err := s.user(ctx, `u.name = $1`, strings.ToLower(strings.TrimSpace(user)))
	if errors.Is(err, store.ErrNone) {
		return gateway.Caller{}, store.Problemf(404, "用户%q不存在", user)
	} else if err != nil {
		return gateway.Caller{}, err
	}
	return gateway.Caller{ID: u.ID, User: u.Name, Agent: agent, Roles: u.All()}, nil
}
