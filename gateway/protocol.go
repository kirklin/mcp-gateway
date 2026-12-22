// Package gateway 是网关核心：加载发布版本，对外说 MCP，对内调用后端。
//
// 核心不关心后端用什么协议。要加一种协议，就新写一个包实现 Importer 和 Invoker，
// 再到 cmd/gateway/protocols.go 里注册。
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tool 是一个后端方法变成工具后的样子。
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"` // JSON Schema 2020-12，根必须是 object
	Write       bool            `json:"write"`       // 会不会改数据。拿不准一律算会
	Protocol    string          `json:"protocol"`

	Key    string   `json:"key,omitempty"`    // 在接口定义里的固定标识，例如 GET /orders/{id}。重新导入时靠它认出是同一个工具
	Host   string   `json:"host,omitempty"`   // 请求会发去哪台主机。凭证只发给它允许的主机
	Source string   `json:"source,omitempty"` // 来自哪个服务，由控制面填。凭证和熔断按它区分
	Fields []string `json:"fields,omitempty"` // 返回里有哪些字段，写进 _fields 的说明给模型看

	// Binding 是协议自己的调用信息，由 Importer 写，由同协议的 Invoker 读。
	// 核心只存、只转交，从不解析。协议之间的差异都关在这里面。
	Binding json.RawMessage `json:"binding"`
}

// Protocol 是一种协议的完整实现。
type Protocol interface {
	Importer
	Invoker
}

// Importer 把接口定义变成工具。只在控制面跑。
type Importer interface {
	Import(ctx context.Context, src Source) (Catalog, error)
}

// Source 说明接口定义在哪儿。Options 的含义由各协议自己定。
type Source struct {
	Protocol   string
	URL        string
	Document   []byte // 直接给出的接口定义。有它就不去 URL 读，适合定义不在网上的服务
	Options    map[string]string
	Credential Credential // 读接口定义要用的凭证
}

// Credential 是访问一个后端要带的东西。有的后端认请求头，有的认网址里的参数。
type Credential struct {
	Header http.Header
	Query  url.Values
}

// Catalog 是一次导入的结果。
type Catalog struct {
	Tools   []Tool
	Skipped []string // 转不了的方法、参数和原因。要报出来，不能悄悄丢掉
	Auth    []string // 接口定义里写的认证方式，给管理员配凭证时参考
}

// NeedsOption 表示导入还缺一个选项。Suggest 是接口定义里写的值，要人核对过才能用。
type NeedsOption struct {
	Name    string
	Suggest []string
}

func (e *NeedsOption) Error() string {
	if len(e.Suggest) == 0 {
		return "请填写 " + e.Name
	}
	return fmt.Sprintf("接口定义中声明的地址为 %s，请确认后填写 %s", strings.Join(e.Suggest, "、"), e.Name)
}

// Import 用 src 指定的协议读取接口定义。结果只是候选，要审核后才能发布。
func Import(ctx context.Context, all map[string]Protocol, src Source) (Catalog, error) {
	p := all[src.Protocol]
	if p == nil {
		return Catalog{}, fmt.Errorf("暂不支持协议类型%q", src.Protocol)
	}
	c, err := p.Import(ctx, src)
	for i := range c.Tools {
		t := &c.Tools[i]
		t.Protocol = src.Protocol
		if t.Key == "" {
			t.Key = t.Name
		}
	}
	return c, err
}

// Namer 返回一个取名函数：把任意名字变成合法的工具名，重名时加序号。
func Namer() func(string) string {
	used := map[string]bool{}
	return func(s string) string {
		var b strings.Builder
		for _, c := range s {
			if validRune(c) {
				b.WriteRune(c)
			} else if n := b.Len(); n > 0 && b.String()[n-1] != '_' {
				b.WriteByte('_')
			}
		}
		base := strings.Trim(b.String(), "_")
		if base == "" {
			base = "tool"
		}
		name := base[:min(len(base), maxName)]
		for i := 2; used[name]; i++ {
			suffix := fmt.Sprintf("_%d", i)
			name = base[:min(len(base), maxName-len(suffix))] + suffix
		}
		used[name] = true
		return name
	}
}

// Claude 的工具名只能用字母、数字、_ 和 -，最长 128 个字符。
// 客户端还会在前面加上 server 名，例如 mcp__orders__，所以这里只用一半，留出余量。
const maxName = 64

func validRune(c rune) bool {
	return c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func validName(s string) bool {
	return s != "" && len(s) <= maxName && !strings.ContainsFunc(s, func(c rune) bool { return !validRune(c) })
}

// Invoker 把一次工具调用变成一次后端请求。只在数据面跑。
type Invoker interface {
	// Compile 在加载版本时跑一次：解析 Binding，备好编解码。
	// 坏配置在这一步就报错，不会拖到线上调用才发现。
	Compile(t Tool) (CallFunc, error)
}

// ClientName 是网关向后端报的名字。用通用的说法，不让第三方知道这是谁的什么系统。
const ClientName = "mcp-client"

// CallFunc 执行一次调用，会被并发使用。
//
// Result.IsError 和 error 的区别：
// IsError 是后端明确回答"不行"（参数不对、查不到），交给模型看，它可以改了重试；
// error 是没拿到回答（超时、断连、5xx），算故障，要告警，细节只进日志。
// 后端说凭证无效（401）时，error 要包着 ErrUnauthorized，核心会换一份凭证重试。
type CallFunc func(ctx context.Context, c Call) (Result, error)

// ErrUnauthorized 表示后端不认网关带去的凭证，请求没有执行。
var ErrUnauthorized = errors.New("上游凭证无效")

// ErrUnavailable 表示网关自己暂时没法核对令牌，不是令牌不对。Verify 返回它时，客户端不会被要求重新登录。
var ErrUnavailable = errors.New("暂无法校验令牌，请稍后重试")

// Call 是一次调用的全部输入。
type Call struct {
	Args   json.RawMessage // 已校验，已合并固定参数
	Header http.Header     // 网关为这次调用准备的下游凭证。客户端的令牌不会出现在这里
	Query  url.Values      // 同上，要放进网址里的那部分
	Caller Caller

	// 下面三个只有 MCP 代理会用：多轮交互要把客户端的能力和回答转给上游。
	Capabilities   *mcp.ClientCapabilities
	InputResponses mcp.InputResponseMap
	RequestState   string
}

// Result 是后端的回答。
type Result struct {
	JSON    json.RawMessage
	IsError bool
	MCP     *mcp.CallToolResult // 只有 MCP 代理填：上游结果原样透传
}

// Caller 是验过令牌之后的调用方。
type Caller struct {
	ID      int64    // 用户编号，取这个人的第三方授权时用
	User    string   // 替谁办事。智能体以机器身份调用时，就是它自己
	Agent   string   // 直接来调用的智能体。@ 开头的注册过，身份核实过；其他的名字是自称的
	Via     []string // 在它之前还经过了哪些智能体，离用户近的在前
	Roles   []string // 给授权策略用
	Servers []string // 令牌只能用在这几个 server 上。nil 表示不限
}

// Alone 报告是不是智能体在独立运行，背后没有用户。用户名不会以 @ 开头。
func (c Caller) Alone() bool { return strings.HasPrefix(c.User, "@") }

// Actor 是令牌里的 act（RFC 8693）：最外层是直接来调用的，越往里离用户越近。
type Actor struct {
	Sub string `json:"sub"`
	Act *Actor `json:"act,omitempty"`
}

// Actor 把整条调用链写成 act。不知道是哪个智能体时返回 nil。
func (c Caller) Actor() *Actor {
	var a *Actor
	for _, name := range append(slices.Clone(c.Via), c.Agent) {
		if name != "" {
			a = &Actor{name, a}
		}
	}
	return a
}

// Chain 把 act 展开，离用户近的在前。
func (a *Actor) Chain() []string {
	var out []string
	for ; a != nil; a = a.Act {
		out = append(out, a.Sub)
	}
	slices.Reverse(out)
	return out
}

// 注册过的智能体也有地址。它不是网页，只用来说明令牌是写给谁的。
func AgentURL(base, id string) string { return base + "/agents/" + id }

const (
	// AccessToken 是网关签给智能体的令牌的类型（RFC 9068）。签给服务的是普通的 JWT，两种不能混用。
	AccessToken = "at+jwt"

	// HandoffTTL 是交给另一个智能体的令牌能用多久。收到的智能体要证明自己的身份才能用它，
	// 所以泄露了别人也用不了，可以留得久一点，够它把事情办完。
	HandoffTTL = time.Hour
)

// ErrNoUser 表示这次调用需要用户本人参与，但智能体在独立运行。
var ErrNoUser = errors.New("机器身份调用，无法获取用户授权")
