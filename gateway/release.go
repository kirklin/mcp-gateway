package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Release 是线上的全部 MCP Server。数据面只认它，不连数据库。
type Release struct {
	Version string   `json:"version"` // 任何一个 MCP Server 换了版本，它都会变
	Servers []Server `json:"servers"`
}

// Server 是一个 MCP Server 的一个版本，地址是 /{slug}/mcp。
type Server struct {
	ID           int64       `json:"id,omitempty"`      // 版本的编号。发布过的版本不会再改，所以编号一样，内容就一样
	Version      int         `json:"version,omitempty"` // 是这个 MCP Server 的第几个版本
	Slug         string      `json:"slug"`
	Instructions string      `json:"instructions,omitempty"`
	Tools        []Published `json:"tools"`
}

// Published 是审批通过、对外可见的工具：导入结果加上人工改动。
type Published struct {
	Tool
	Fixed      map[string]json.RawMessage `json:"fixed,omitempty"`      // 固定参数：模型看不到，也改不了。键可以是 body.tenant 这样的路径
	Confirm    string                     `json:"confirm,omitempty"`    // 执行前怎么问用户，空表示不问
	Select     bool                       `json:"select,omitempty"`     // 允许模型用 _fields 只取部分返回字段。对代理来的 MCP 工具无效
	Mask       *Mask                      `json:"mask,omitempty"`       // 盖掉返回里的哪些敏感内容。不填用默认的
	RatePerMin int                        `json:"ratePerMin,omitempty"` // 每人平均每分钟最多几次。不填用默认的
	TimeoutMs  int                        `json:"timeoutMs,omitempty"`  // 默认 30 秒
}

const (
	// ConfirmClient 由客户端弹窗询问。能防模型误操作，防不了恶意客户端，因为答案是客户端填的。
	ConfirmClient = "client"
	// ConfirmPage 在网关自己的网页上确认，用户要先登录。转账这类操作要用它。
	ConfirmPage = "page"
)

// fieldsArg 是网关加给模型用的参数，不会传给后端。
const fieldsArg = "_fields"

// snapshot 是编译好的版本，建成之后只读。
type snapshot struct {
	version string
	servers map[string]*server
}

type server struct {
	Server
	mcp    *mcp.Server
	tools  map[string]*tool
	broken bool // 有工具没编译成功
}

type tool struct {
	Published
	version int // 所在 MCP Server 的第几个版本
	call    CallFunc
	args    *jsonschema.Resolved // 对外的参数 schema，用来校验
	listed  *mcp.Tool            // tools/list 里给客户端看的样子
	mask    *masker
	terms   map[string]float64 // 按需查找用的词
}

func (s *snapshot) tool(slug, name string) *tool {
	if s == nil || s.servers[slug] == nil {
		return nil
	}
	return s.servers[slug].tools[name]
}

// Load 编译并切换到新的内容。只编译换了版本的 MCP Server，其他的直接沿用。
//
// 某个工具编译失败时，沿用它的上一个可用版本，其他工具照常更新；返回的错误用来告警。
// 切换是原子的，正在处理的请求继续用旧版本跑完。
func (g *Gateway) Load(r Release) error {
	next, err := g.build(r, g.current.Load())
	g.current.Store(next)
	return err
}

// Check 只编译，不切换。发布之前用它把坏工具都找出来。
func (g *Gateway) Check(s Server) error {
	_, err := g.build(Release{Servers: []Server{s}}, nil)
	return err
}

func (g *Gateway) build(r Release, old *snapshot) (*snapshot, error) {
	next := &snapshot{version: r.Version, servers: map[string]*server{}}
	var errs []error
	for _, s := range r.Servers {
		if !ValidSlug(s.Slug) || next.servers[s.Slug] != nil {
			errs = append(errs, fmt.Errorf("MCP Server 名称%q无效或重复", s.Slug))
			continue
		}
		if old != nil && s.ID != 0 {
			if was := old.servers[s.Slug]; was != nil && was.ID == s.ID && !was.broken {
				next.servers[s.Slug] = was
				continue
			}
		}
		srv := &server{Server: s, tools: map[string]*tool{}}
		for _, p := range s.Tools {
			if srv.tools[p.Name] != nil {
				errs = append(errs, fmt.Errorf("%s/%s：工具名称重复", s.Slug, p.Name))
				continue
			}
			t, err := g.compile(p)
			if err != nil {
				errs, srv.broken = append(errs, fmt.Errorf("%s/%s：%w", s.Slug, p.Name, err)), true
				if t = old.tool(s.Slug, p.Name); t == nil {
					continue
				}
			} else {
				t.version = s.Version
			}
			srv.tools[p.Name] = t
		}
		srv.mcp = g.newMCPServer(s, srv.tools)
		next.servers[s.Slug] = srv
	}
	return next, errors.Join(errs...)
}

// ValidSlug 报告 s 能不能当 MCP Server 的名字。
func ValidSlug(s string) bool { return validName(s) && s != DiscoverSlug }

// Version 是正在使用的版本。
func (g *Gateway) Version() string { return g.current.Load().version }

// Has 报告现在有没有这个 server。
func (g *Gateway) Has(slug string) bool {
	return slug == DiscoverSlug || g.current.Load().servers[slug] != nil
}

// Paused 列出因为连续故障而暂停调用的工具。
func (g *Gateway) Paused() []string { return g.breaker.paused() }

// Servers 列出线上的全部 MCP Server。
func (g *Gateway) Servers() []Server {
	return g.list(func(string, Published) bool { return true })
}

// Visible 列出一个调用方在每个 MCP Server 里能用的工具。
func (g *Gateway) Visible(c Caller) []Server {
	return g.list(g.cfg.Allow(c))
}

func (g *Gateway) list(keep func(slug string, p Published) bool) []Server {
	out := []Server{}
	for _, s := range g.current.Load().servers {
		v := Server{ID: s.ID, Version: s.Version, Slug: s.Slug, Instructions: s.Instructions}
		for _, t := range s.tools {
			if keep(s.Slug, t.Published) {
				v.Tools = append(v.Tools, t.Published)
			}
		}
		if len(v.Tools) > 0 {
			slices.SortFunc(v.Tools, func(a, b Published) int { return strings.Compare(a.Name, b.Name) })
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b Server) int { return strings.Compare(a.Slug, b.Slug) })
	return out
}

// compile 校验一个工具并备好调用函数。
func (g *Gateway) compile(p Published) (*tool, error) {
	iv := g.cfg.Protocols[p.Protocol]
	if iv == nil {
		return nil, fmt.Errorf("暂不支持协议类型%q", p.Protocol)
	}
	if !validName(p.Name) {
		return nil, errors.New("工具名称仅支持字母、数字、_ 和 -，最多64个字符")
	}
	if p.Confirm != "" && p.Confirm != ConfirmClient && p.Confirm != ConfirmPage {
		return nil, fmt.Errorf("确认方式%q无效", p.Confirm)
	}
	mask := g.cfg.Mask
	if p.Mask != nil {
		mask = p.Mask
	}
	for _, t := range mask.Types {
		if !slices.Contains(MaskTypes, t) {
			return nil, fmt.Errorf("脱敏类型%q无效", t)
		}
	}
	schema, err := publicSchema(p)
	if err != nil {
		return nil, err
	}
	resolved, err := validator(schema)
	if err != nil {
		return nil, fmt.Errorf("参数格式错误：%w", err)
	}
	call, err := iv.Compile(p.Tool)
	if err != nil {
		return nil, fmt.Errorf("调用方式错误：%w", err)
	}
	listed := &mcp.Tool{
		Name:        p.Name,
		Description: p.Description,
		InputSchema: schema,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: !p.Write},
	}
	if err := acceptable(listed); err != nil {
		return nil, err
	}
	return &tool{Published: p, call: call, args: resolved, listed: listed, mask: mask.compile(), terms: index(p)}, nil
}

// acceptable 先在一个用完就扔的 server 上注册一遍。SDK 遇到不合格的定义会 panic，
// 而定义可能来自第三方，不能让它拖垮整个网关。
func acceptable(t *mcp.Tool) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("工具格式错误：%v", r)
		}
	}()
	mcp.NewServer(&mcp.Implementation{Name: "check"}, nil).AddTool(t, nil)
	return nil
}

// publicSchema 算出给模型看的参数 schema：去掉固定参数，按需加上 _fields。
func publicSchema(p Published) (json.RawMessage, error) {
	var s map[string]any
	if err := decode(p.InputSchema, &s); err != nil {
		return nil, fmt.Errorf("参数格式错误：%w", err)
	}
	if s["type"] != "object" {
		return nil, errors.New(`参数格式错误，最外层需为 "type": "object"`)
	}
	props, _ := s["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
		s["properties"] = props
	}
	for path, v := range p.Fixed {
		if !json.Valid(v) {
			return nil, fmt.Errorf("固定参数 %s 格式错误，仅支持 JSON", path)
		}
		if err := hide(s, s, strings.Split(path, ".")); err != nil {
			return nil, fmt.Errorf("固定参数 %s %w", path, err)
		}
	}
	if p.Select {
		desc := "仅返回指定的字段，用点号表示嵌套，例如 user.name。响应较大时请使用。"
		if len(p.Fields) > 0 {
			desc += "可用字段：" + strings.Join(p.Fields, "、") + "。"
		}
		props[fieldsArg] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
	}
	walk(s, func(m map[string]any) {
		// x-mcp-header 要求客户端把参数再抄一份到请求头。那是给上游看的，
		// 由网关调上游时去抄，不用麻烦客户端。
		if _, ok := m["x-mcp-header"].(string); ok {
			delete(m, "x-mcp-header")
		}
	})
	return json.Marshal(s)
}

// hide 从 schema 里去掉一个固定参数。路径有几段，就往对象里走几层。
func hide(root, s map[string]any, path []string) error {
	props, _ := s["properties"].(map[string]any)
	child, ok := props[path[0]]
	if !ok {
		return errors.New("不存在")
	}
	if len(path) > 1 {
		m, _ := child.(map[string]any)
		if ref, ok := m["$ref"].(string); ok { // 共用的定义要先抄一份再改，不然别处也会少掉这个字段
			defs, _ := root["$defs"].(map[string]any)
			target, ok := defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
			if !ok {
				return fmt.Errorf("引用的 %s 不存在", ref)
			}
			raw, err := json.Marshal(target)
			if err != nil {
				return err
			}
			var own map[string]any
			if err := decode(raw, &own); err != nil {
				return err
			}
			for k, v := range m {
				if k != "$ref" {
					own[k] = v
				}
			}
			m = own
			props[path[0]] = m
		}
		return hide(root, m, path[1:])
	}
	delete(props, path[0])
	required, _ := s["required"].([]any)
	required = slices.DeleteFunc(slices.Clone(required), func(v any) bool { return v == path[0] })
	delete(s, "required")
	if len(required) > 0 {
		s["required"] = required
	}
	return nil
}

// put 把固定参数放进参数里，中间缺的对象会补上。模型在同一位置给了值，也会被盖掉。
func put(m map[string]any, path []string, v json.RawMessage) error {
	if len(path) == 1 {
		m[path[0]] = v
		return nil
	}
	if m[path[0]] == nil {
		m[path[0]] = map[string]any{}
	}
	child, ok := m[path[0]].(map[string]any)
	if !ok {
		return fmt.Errorf("参数 %s 需为一组字段", path[0])
	}
	return put(child, path[1:], v)
}

// validator 备好参数校验。Go 的正则不支持 (?!…) 这类写法，遇到就跳过那一条，后端自己还会校验。
func validator(schema json.RawMessage) (*jsonschema.Resolved, error) {
	var m map[string]any
	if err := decode(schema, &m); err != nil {
		return nil, err
	}
	walk(m, func(m map[string]any) {
		if p, ok := m["pattern"].(string); ok {
			if _, err := regexp.Compile(p); err != nil {
				delete(m, "pattern")
			}
		}
	})
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	return s.Resolve(nil)
}

func walk(v any, f func(map[string]any)) {
	switch v := v.(type) {
	case map[string]any:
		f(v)
		for _, child := range v {
			walk(child, f)
		}
	case []any:
		for _, child := range v {
			walk(child, f)
		}
	}
}

// circuit 是熔断用的键。同一个后端方法放进几个 MCP Server，算同一个。
func (t *tool) circuit() string { return t.Source + " " + t.Key }

func (t *tool) timeout() time.Duration {
	if t.TimeoutMs > 0 {
		return time.Duration(t.TimeoutMs) * time.Millisecond
	}
	return 30 * time.Second
}

// decode 解析 JSON 并保留数字原文，避免大整数丢精度。
func decode(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(v)
}
