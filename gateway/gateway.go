package gateway

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp-gateway/limit"
)

// Config 是网关的接线方式。身份、授权、凭证、确认和审计都从这里接进来，核心自己不碰数据库。
type Config struct {
	BaseURL     string   // 对外地址，例如 https://mcp.example.com
	AuthServers []string // 签发令牌的授权服务器，告诉客户端去哪儿登录
	Secret      []byte   // 32 字节，加密多轮交互的状态。所有副本必须一样
	Protocols   map[string]Protocol

	// Verify 验证令牌。令牌必须是签发给 resource 的，发给别的服务的令牌一律不收。
	// expires 必填，没有有效期的令牌会被拒绝。
	Verify func(ctx context.Context, token, resource string) (c Caller, expires time.Time, err error)

	// Allow 决定谁能用哪个工具，列表和调用都会问它。先给出是谁，再逐个工具问，
	// 这样和这个人无关的规则只用排除一次，查找时要问几千个工具也不慢。
	Allow func(c Caller) func(server string, t Published) bool

	// Credentials 为一次下游调用准备凭证：取服务密钥、签内部令牌，或取用户授权过的第三方令牌。
	// 用户还没授权第三方时返回 *NeedsLogin。
	Credentials func(ctx context.Context, c Caller, server string, t Tool) (Credential, error)

	// Rejected 在后端不认凭证时调用，让这份凭证失效。返回真，核心就重新取一份重试一次。可以不配。
	Rejected func(ctx context.Context, c Caller, t Tool, used Credential) (retry bool)

	// Once 报告 id 是不是第一次出现，保证一次确认只执行一次。
	// 默认实现只在本进程内有效，多副本要换成共享存储。出错时当作不能执行。
	Once func(ctx context.Context, id string, ttl time.Duration) (first bool, err error)

	// Approve 处理在网页上做的确认：还没人同意时返回确认页的地址；用户拒绝了返回 ErrDeclined；
	// 两样都没有，表示用户同意过，而且这次同意已经用掉，可以执行。
	Approve func(ctx context.Context, a Approval) (page string, err error)

	Audit func(Event) // 每次调用记一条

	UserWait       time.Duration // 用户同意去网页上授权或确认后，等多久再重新询问。默认 20 秒
	MaxResultBytes int           // 默认 100 KB
	RatePerMin     int           // 每人每个工具平均每分钟最多几次。默认 60
	BreakAfter     int           // 一个工具连续出几次故障就暂停调用。默认 5
	BreakFor       time.Duration // 暂停多久。默认 30 秒
	Mask           *Mask         // 默认盖掉哪些敏感内容。不配就用 DefaultMask
}

// NeedsLogin 表示用户要先打开 URL 授权第三方服务。
//
// URL 必须是网关自己的网页，由它跳去第三方。网页要先让用户登录，确认打开它的人就是发起调用的人，
// 否则攻击者可以把链接发给别人，骗到别人的授权。URL 里不能有个人信息，也不能不登录就直接生效。
type NeedsLogin struct{ URL string }

func (e *NeedsLogin) Error() string { return "用户未授权第三方服务" }

// Approval 是一次要在网页上确认的操作。
type Approval struct {
	Caller       Caller
	Server, Tool string
	Args         json.RawMessage // 给用户看的参数，不含固定参数
	Digest       [32]byte        // 真正要执行的参数的摘要。同意的是哪组参数，就只能执行哪组
}

// ErrDeclined 表示用户在确认页上拒绝了。
var ErrDeclined = errors.New("用户已拒绝")

// Event 是一条审计记录。不记参数和返回内容，那里面可能有敏感数据；各协议返回的 error 也要遵守。
type Event struct {
	Time                      time.Time
	User, Agent, Server, Tool string
	Via                       []string // 在这个智能体之前，还经过了哪些
	Write                     bool
	Outcome                   string // 见下面的说明
	Detail                    string // 故障细节，只进日志，不给模型
	Duration                  time.Duration
	Version                   int    // 当时用的是 MCP Server 的第几个版本
	Trace                     string // 客户端带来的链路编号，方便和后端日志对上
}

// Outcome 的取值：
//
//	ok          成功
//	tool_error  后端明确说不行，或结果给不出来
//	invalid     参数不对，或客户端缺少需要的能力
//	denied      没有权限
//	limited     调用太频繁
//	broken      后端连续故障，暂停调用
//	asked       在等用户确认、授权或补充信息
//	declined    用户拒绝了
//	stale       确认已失效
//	canceled    客户端自己取消了
//	failed      故障，要告警

// Gateway 是数据面。除了限流和熔断的计数，没有任何跨请求的状态，所以副本可以随意增减。
type Gateway struct {
	cfg      Config
	aead     cipher.AEAD
	limits   limit.Keyed
	breaker  breaker
	discover *mcp.Server
	current  atomic.Pointer[snapshot]
}

// New 创建网关。之后要先 Load 一个版本才能对外服务。
func New(cfg Config) (*Gateway, error) {
	if cfg.Verify == nil || cfg.Allow == nil || cfg.Credentials == nil {
		return nil, errors.New("需配置 Verify、Allow 和 Credentials")
	}
	if len(cfg.Secret) != 32 {
		return nil, errors.New("Secret 需为32字节")
	}
	block, err := aes.NewCipher(cfg.Secret)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	if cfg.Once == nil {
		cfg.Once = memoryOnce()
	}
	if cfg.Audit == nil {
		cfg.Audit = func(Event) {}
	}
	if cfg.Mask == nil {
		m := DefaultMask()
		cfg.Mask = &m
	}
	def(&cfg.UserWait, 20*time.Second)
	def(&cfg.MaxResultBytes, 100<<10)
	def(&cfg.RatePerMin, 60)
	def(&cfg.BreakAfter, 5)
	def(&cfg.BreakFor, 30*time.Second)
	g := &Gateway{cfg: cfg, aead: aead}
	g.breaker.after, g.breaker.wait = cfg.BreakAfter, cfg.BreakFor
	g.discover = g.newDiscoverServer()
	g.current.Store(&snapshot{servers: map[string]*server{}})
	return g, nil
}

func def[T comparable](v *T, d T) {
	if *v == *new(T) {
		*v = d
	}
}

func memoryOnce() func(context.Context, string, time.Duration) (bool, error) {
	var mu sync.Mutex
	seen := map[string]time.Time{}
	return func(_ context.Context, id string, ttl time.Duration) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		for k, exp := range seen {
			if now.After(exp) {
				delete(seen, k)
			}
		}
		if _, dup := seen[id]; dup {
			return false, nil
		}
		seen[id] = now.Add(ttl)
		return true, nil
	}
}

// maxRequest 限制一次 MCP 请求的大小。
const maxRequest = 4 << 20

func limitBody(h http.Handler) http.Handler { return http.MaxBytesHandler(h, maxRequest) }
