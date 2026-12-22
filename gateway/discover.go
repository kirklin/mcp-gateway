package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DiscoverSlug 是内置的按需查找 server，地址是 /all/mcp。
//
// 工具多的时候，把定义全部塞给模型会占满上下文。它只有三个工具：先查找，再看参数，最后调用。
// 能查到、能调用的，就是调用方本来有权限用的那些；确认、限流、隐藏敏感信息也和直接调用一样。
const DiscoverSlug = "all"

const discoverHelp = "聚合了全部 MCP Server 中的工具，不会一次列出。请先用 search_tools 检索工具，再用 get_tool 查看参数，最后用 call_tool 调用。"

var discoverTools = []*mcp.Tool{
	{
		Name:        "search_tools",
		Description: "根据用途检索工具，返回所属的 MCP Server（server）、名称和描述。不填写 query 时，列出全部 MCP Server。",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{
			"query":{"type":"string","description":"用途，例如：查询订单物流"},
			"server":{"type":"string","description":"仅在该 MCP Server 中查找"},
			"limit":{"type":"integer","minimum":1,"maximum":50,"description":"最多返回的数量，默认为10"},
			"offset":{"type":"integer","minimum":0,"description":"跳过前面的数量，用于翻页"}}}`),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	},
	{
		Name:        "get_tool",
		Description: "查看工具的完整描述和参数，调用前请先查看。",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["server","name"],"properties":{
			"server":{"type":"string"},"name":{"type":"string"}}}`),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	},
	{
		Name:        "call_tool",
		Description: "调用工具。参数格式可用 get_tool 查看。",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["server","name"],"properties":{
			"server":{"type":"string"},"name":{"type":"string"},"arguments":{"type":"object","description":"工具的参数"}}}`),
	},
}

type discoverArgs struct {
	Query     string          `json:"query"`
	Limit     int             `json:"limit"`
	Offset    int             `json:"offset"`
	Server    string          `json:"server"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func (g *Gateway) newDiscoverServer() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: DiscoverSlug, Version: "1"}, &mcp.ServerOptions{
		Instructions: discoverHelp,
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs = 3600_000
			c.CacheScope = "private"
		},
	})
	for _, t := range discoverTools {
		srv.AddTool(t, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var in discoverArgs
			if len(req.Params.Arguments) > 0 {
				if err := json.Unmarshal(req.Params.Arguments, &in); err != nil {
					return toolError("参数错误：" + err.Error()), nil
				}
			}
			c := callerOf(req.Extra)
			if t.Name == "call_tool" {
				return g.relay(ctx, c, in, req)
			}
			start, res := time.Now(), (*mcp.CallToolResult)(nil)
			if t.Name == "search_tools" {
				res = g.search(c, in)
			} else {
				res = g.describe(c, in)
			}
			outcome := "ok"
			if res.IsError {
				outcome = "invalid"
			}
			g.cfg.Audit(Event{Time: start, User: c.User, Agent: c.Agent, Via: c.Via, Server: DiscoverSlug, Tool: t.Name, Outcome: outcome,
				Duration: time.Since(start), Trace: traceID(req.Params.Meta)})
			return res, nil
		})
	}
	return srv
}

// relay 把 call_tool 变成对真正工具的调用。进度和用户的回答都原样带过去，所以确认和授权照常工作。
func (g *Gateway) relay(ctx context.Context, c Caller, in discoverArgs, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	missing := toolError(fmt.Sprintf("工具 %s/%s 不存在，请先用 search_tools 查找。", in.Server, in.Name))
	t := g.current.Load().tool(in.Server, in.Name)
	if t == nil {
		return missing, nil
	}
	p := *req.Params
	p.Name, p.Arguments = in.Name, in.Arguments
	res, err := g.handle(in.Server, t)(ctx, &mcp.CallToolRequest{Session: req.Session, Params: &p, Extra: req.Extra, ID: req.ID})
	if wire := (*jsonrpc.Error)(nil); errors.As(err, &wire) && wire.Code == jsonrpc.CodeInvalidParams {
		return missing, nil // 没权限，和不存在说同样的话
	}
	return res, err
}

func (g *Gateway) describe(c Caller, in discoverArgs) *mcp.CallToolResult {
	now := g.current.Load()
	t := now.tool(in.Server, in.Name)
	if t == nil || !g.cfg.Allow(c)(in.Server, t.Published) {
		return toolError(fmt.Sprintf("工具 %s/%s 不存在，请先用 search_tools 查找。", in.Server, in.Name))
	}
	out := map[string]any{
		"server": in.Server, "name": t.Name, "description": t.Description,
		"write": t.Write, "inputSchema": t.listed.InputSchema,
	}
	if help := now.servers[in.Server].Instructions; help != "" { // 直接连 MCP Server 时，一连上就能看到它；从这里来的只能在这时告诉
		out["instructions"] = help
	}
	return toolJSON(out)
}

func (g *Gateway) search(c Caller, in discoverArgs) *mcp.CallToolResult {
	type found struct {
		Server      string `json:"server"`
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		Write       bool   `json:"write,omitempty"`
	}
	type hit struct {
		*tool
		server string
		score  float64
	}
	type group struct {
		Server       string `json:"server"`
		Instructions string `json:"instructions,omitempty"`
		Tools        int    `json:"tools"`
	}
	var hits []hit
	groups := []group{}
	allow := g.cfg.Allow(c)
	for slug, s := range g.current.Load().servers {
		if in.Server != "" && in.Server != slug {
			continue
		}
		n := 0
		for _, t := range s.tools {
			if allow(slug, t.Published) {
				n++
				hits = append(hits, hit{tool: t, server: slug})
			}
		}
		if n > 0 {
			groups = append(groups, group{slug, s.Instructions, n})
		}
	}
	query := slices.Compact(slices.Sorted(slices.Values(words(in.Query))))
	if len(query) == 0 && in.Server == "" {
		slices.SortFunc(groups, func(a, b group) int { return cmp.Compare(a.Server, b.Server) })
		return toolJSON(map[string]any{"servers": groups})
	}
	for _, w := range query { // 越少见的词越能说明问题，所以给的分越高
		n := 0
		for _, h := range hits {
			if h.terms[w] > 0 {
				n++
			}
		}
		if n == 0 {
			continue
		}
		rare := math.Log(1 + float64(len(hits))/float64(n))
		for i := range hits {
			hits[i].score += rare * hits[i].terms[w]
		}
	}
	if len(query) > 0 {
		hits = slices.DeleteFunc(hits, func(h hit) bool { return h.score == 0 })
	}
	slices.SortFunc(hits, func(a, b hit) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.server, b.server), cmp.Compare(a.Name, b.Name))
	})
	limit := in.Limit
	def(&limit, 10)
	from := max(0, min(in.Offset, len(hits)))
	page := []found{}
	for _, h := range hits[from:min(from+max(1, min(limit, 50)), len(hits))] {
		page = append(page, found{h.server, h.Name, brief(h.Description), h.Write})
	}
	out := map[string]any{"tools": page}
	if more := len(hits) - from - len(page); more > 0 {
		out["more"] = more
	}
	if in.Server != "" && len(groups) == 1 && groups[0].Instructions != "" {
		out["instructions"] = groups[0].Instructions
	}
	if len(hits) == 0 {
		out["hint"] = "未找到工具，请更换关键词，或不填写 query 查看全部 MCP Server。"
	}
	return toolJSON(out)
}

func toolJSON(v any) *mcp.CallToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolError(err.Error())
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}, StructuredContent: json.RawMessage(raw)}
}

// brief 只留说明的开头，查找时够判断就行。
func brief(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if r := []rune(line); len(r) > 160 {
		return string(r[:160]) + "…"
	}
	return line
}

// index 算出一个工具能被哪些词查到。名字里的词分量最重。
func index(p Published) map[string]float64 {
	terms := map[string]float64{}
	add := func(s string, weight float64) {
		for _, w := range words(s) {
			terms[w] = max(terms[w], weight)
		}
	}
	add(p.Description, 1)
	var s struct {
		Properties map[string]struct{ Description string }
	}
	if json.Unmarshal(p.InputSchema, &s) == nil { // 有的 schema 里 properties 不是对象，不影响使用
		for name, prop := range s.Properties {
			add(name, 0.6)
			add(prop.Description, 0.4)
		}
	}
	add(p.Name, 3)
	return terms
}

// words 把文字拆成词。英文按单词拆，驼峰也拆开；中文没有空格，按相邻两个字拆。
func words(s string) []string {
	var out []string
	var word, han []rune
	flush := func() {
		if len(word) > 1 {
			w := strings.ToLower(string(word))
			if len(w) > 3 && !strings.HasSuffix(w, "ss") {
				w = strings.TrimSuffix(w, "s") // orders 和 order 算同一个词
			}
			out = append(out, w)
		}
		if len(han) == 1 {
			out = append(out, string(han))
		}
		for i := 1; i < len(han); i++ {
			out = append(out, string(han[i-1:i+1]))
		}
		word, han = nil, nil
	}
	var prev rune
	for _, c := range s {
		switch {
		case unicode.In(c, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul):
			if len(word) > 0 {
				flush()
			}
			han = append(han, c)
		case unicode.IsLetter(c) || unicode.IsDigit(c):
			if len(han) > 0 || unicode.IsUpper(c) && unicode.IsLower(prev) {
				flush()
			}
			word = append(word, c)
		default:
			flush()
		}
		prev = c
	}
	flush()
	return out
}
