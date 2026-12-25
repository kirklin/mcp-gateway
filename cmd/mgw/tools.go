package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// session 是和网关的一次连接。网关的 /all/mcp 只有三个工具：查找、查看、调用。
type session struct {
	*mcp.ClientSession
	app *app
}

func (a *app) connect(ctx context.Context, acc *account) (*session, error) {
	elicit := &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}
	if a.terminal { // 没有终端就不能当场询问，网关会改成在网页上确认
		elicit.Form = &mcp.FormElicitationCapabilities{}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "mgw", Version: "1"}, &mcp.ClientOptions{
		Logger:       slog.New(slog.DiscardHandler),
		Capabilities: &mcp.ClientCapabilities{Elicitation: elicit}, ElicitationHandler: func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return a.ask(ctx, acc.url, req.Params)
		},
	})
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: acc.url + "/all/mcp", HTTPClient: &http.Client{Transport: acc}, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err != nil {
		return nil, a.explain(ctx, err)
	}
	return &session{cs, a}, nil
}

// open 按当前的登录连接网关。
func (a *app) open(ctx context.Context) (*session, error) {
	acc, err := a.account()
	if err != nil {
		return nil, err
	}
	return a.connect(ctx, acc)
}

// explain 从 SDK 的错误里找出真正的原因。
func (a *app) explain(ctx context.Context, err error) error {
	var own *failure
	var wire *jsonrpc.Error
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &own):
		return own
	case a.asked != "" && strings.Contains(err.Error(), "exceeded maximum retries"):
		return failf(codeUser, "等待超时，操作未执行。在浏览器中完成后，请使用相同的参数再次运行")
	case errors.As(err, &wire):
		return failf(codeFailed, "网关返回错误：%s", wire.Message)
	}
	return failf(codeGateway, "网关的响应无效：%v", err)
}

func (s *session) tool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return nil, s.app.explain(ctx, err)
	}
	return res, nil
}

type group struct {
	Server       string
	Instructions string
	Tools        int
}

type hit struct {
	Server, Name, Description string
	Write                     bool
}

type found struct {
	Servers      []group
	Tools        []hit
	More         int
	Instructions string // MCP Server 的说明，指定了 MCP Server 才有
}

func (s *session) find(ctx context.Context, args map[string]any) (out found, err error) {
	res, err := s.tool(ctx, "search_tools", args)
	if err != nil {
		return out, err
	}
	text := textOf(res)
	if res.IsError {
		return out, failf(codeFailed, "%s", text)
	}
	if json.Unmarshal([]byte(text), &out) != nil {
		return out, failf(codeGateway, "网关的响应无效：%s", clip(text, 200))
	}
	return out, nil
}

func (s *session) groups(ctx context.Context) ([]group, error) {
	out, err := s.find(ctx, map[string]any{})
	return out.Servers, err
}

const pageSize = 50 // 网关一次最多给这么多

func (a *app) list(ctx context.Context, fs *flag.FlagSet, args []string) error {
	args, err := parse(fs, args, 1)
	if err != nil {
		return err
	}
	s, err := a.open(ctx)
	if err != nil {
		return err
	}
	defer s.Close()
	if len(args) == 0 {
		groups, err := s.groups(ctx)
		if err != nil {
			return err
		}
		for _, g := range groups {
			fmt.Fprintf(a.out, "%s  %d个工具%s\n", g.Server, g.Tools, after("  ", firstLine(g.Instructions)))
		}
		if len(groups) == 0 {
			fmt.Fprintln(a.out, "暂无可用的 MCP Server")
		}
		return nil
	}
	for from := 0; ; {
		out, err := s.find(ctx, map[string]any{"server": args[0], "limit": pageSize, "offset": from})
		if err != nil {
			return err
		}
		if from == 0 && len(out.Tools) == 0 {
			return failf(codeFailed, "MCP Server %s 不存在或无权使用，可使用 mgw list 查看", args[0])
		}
		if from == 0 && out.Instructions != "" {
			fmt.Fprintln(a.out, strings.TrimSpace(out.Instructions)+"\n")
		}
		a.hits(out.Tools)
		if from += len(out.Tools); out.More == 0 || len(out.Tools) == 0 {
			return nil
		}
	}
}

func (a *app) search(ctx context.Context, fs *flag.FlagSet, args []string) error {
	where := fs.String("server", "", "仅在该 `MCP Server` 中查找")
	limit := fs.Int("limit", 0, "最多显示的`数量`，至多50。不填写时为10")
	args, err := parse(fs, args, -1)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return failf(codeUsage, "请填写用途，例如 mgw search 查询订单")
	}
	s, err := a.open(ctx)
	if err != nil {
		return err
	}
	defer s.Close()
	ask := map[string]any{"query": strings.Join(args, " "), "limit": max(1, min(cmp.Or(*limit, 10), pageSize))}
	if *where != "" {
		ask["server"] = *where
	}
	out, err := s.find(ctx, ask)
	if err != nil {
		return err
	}
	a.hits(out.Tools)
	if len(out.Tools) == 0 {
		fmt.Fprintln(a.out, "未找到工具，请更换用途，或使用 mgw list 查看全部 MCP Server")
	} else if out.More > 0 {
		fmt.Fprintf(a.out, "另有%d个相关的工具，可使用 --limit 显示更多\n", out.More)
	}
	return nil
}

func (a *app) hits(tools []hit) {
	for _, t := range tools {
		kind := ""
		if t.Write {
			kind = "（写操作）"
		}
		fmt.Fprintf(a.out, "%s/%s%s%s\n", t.Server, t.Name, kind, after("  ", t.Description))
	}
}

// detail 是一个工具的说明和参数。
type detail struct {
	Server, Name, Description string
	Write                     bool
	InputSchema               json.RawMessage
	Instructions              string // MCP Server 的说明
}

// detail 取一个工具的说明和参数。path 是 MCP Server/工具。
func (s *session) detail(ctx context.Context, path string) (*detail, error) {
	group, name, _ := strings.Cut(path, "/")
	res, err := s.tool(ctx, "get_tool", map[string]any{"server": group, "name": name})
	if err != nil {
		return nil, err
	}
	if res.IsError {
		return nil, failf(codeFailed, "工具 %s 不存在或无权使用，可使用 mgw search 查找", path)
	}
	d := new(detail)
	if err := json.Unmarshal([]byte(textOf(res)), d); err != nil {
		return nil, failf(codeGateway, "网关的响应无效：%v", err)
	}
	return d, nil
}

func checkPath(args []string, command string) error {
	if len(args) == 0 {
		return failf(codeUsage, "请填写工具，例如 mgw %s orders/getOrder", command)
	}
	if group, name, ok := strings.Cut(args[0], "/"); !ok || group == "" || name == "" {
		return failf(codeUsage, "工具的格式为 <server>/<tool>，例如 orders/getOrder")
	}
	return nil
}

func (a *app) show(ctx context.Context, fs *flag.FlagSet, args []string) error {
	args, err := parse(fs, args, 1)
	if err != nil {
		return err
	}
	if err := checkPath(args, "show"); err != nil {
		return err
	}
	s, err := a.open(ctx)
	if err != nil {
		return err
	}
	defer s.Close()
	d, err := s.detail(ctx, args[0])
	if err != nil {
		return err
	}
	root, err := parseSchema(d.InputSchema)
	if err != nil {
		return err
	}
	kind := "只读"
	if d.Write {
		kind = "写操作"
	}
	fmt.Fprintf(a.out, "%s（%s）\n", args[0], kind)
	if text := strings.TrimSpace(d.Description); text != "" {
		fmt.Fprintln(a.out, text)
	}
	if help := strings.TrimSpace(d.Instructions); help != "" {
		fmt.Fprintf(a.out, "\nMCP Server %s 的使用说明：\n%s\n", d.Server, help)
	}
	params := root.params()
	if len(params) == 0 {
		fmt.Fprintln(a.out, "\n无需填写参数")
	} else {
		fmt.Fprintln(a.out, "\n参数：")
	}
	sample := []string{"mgw", "call", args[0]}
	for _, p := range params {
		fmt.Fprintln(a.out, "  "+p.String())
		if p.required {
			sample = append(sample, p.name+"=...")
		}
	}
	if _, ok := root.prop(fieldsArg); ok {
		fmt.Fprint(a.out, "\n可使用 --fields 仅返回需要的字段")
		if known := root.fields(); known != "" {
			fmt.Fprint(a.out, "。可用字段："+known)
		}
		fmt.Fprintln(a.out)
	}
	fmt.Fprintln(a.out, "\n调用："+strings.Join(sample, " "))
	return nil
}

func after(sep, s string) string {
	if s == "" {
		return ""
	}
	return sep + s
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return clip(line, 160)
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}
