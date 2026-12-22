// Package credential 管网关访问后端用的凭证：固定的密钥、网关自己签的令牌、服务间的 OAuth，
// 以及每个用户在第三方那里的授权。
package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

// 凭证的种类。
const (
	Header = "header" // 固定密钥，放在请求头里
	Query  = "query"  // 固定密钥，放在网址参数里
	JWT    = "jwt"    // 网关签的短期令牌，写明是谁、通过哪个 agent 来的
	Client = "client" // 用客户端编号和密钥去授权服务器换令牌，全部用户共用
	User   = "user"   // 每个用户自己去第三方授权
)

// Credential 是一份凭证的配置。密钥只能写，不能读回来。
type Credential struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Hosts     []string  `json:"hosts"` // 只发给这些主机，其他主机一律不给。写法见 covers
	Settings  Settings  `json:"settings" db:"config"`
	HasSecret bool      `json:"hasSecret"`
	UpdatedBy string    `json:"updatedBy"`
	UpdatedAt time.Time `json:"updatedAt"`
}

const columns = `c.id, c.name, c.kind, c.hosts, c.config, c.secret is not null as has_secret, c.updated_by, c.updated_at`

// Settings 是不敏感的部分，各种凭证用到其中不同的几项。
type Settings struct {
	Name   string `json:"name,omitempty"`   // 请求头或网址参数的名字。请求头默认 Authorization
	Prefix string `json:"prefix,omitempty"` // 放在值前面的字，默认 "Bearer "。只有 header 类要自己写全

	Audience string `json:"audience,omitempty"` // jwt：写给谁的。{host} 换成服务的主机名，这样一个服务收到的令牌，不能拿去访问另一个

	Issuer       string   `json:"issuer,omitempty"`
	AuthorizeURL string   `json:"authorizeUrl,omitempty"` // 让用户去授权的网页。可以自带参数，例如 ?access_type=offline
	TokenURL     string   `json:"tokenUrl,omitempty"`
	RevokeURL    string   `json:"revokeUrl,omitempty"`
	ClientID     string   `json:"clientId,omitempty"`
	AuthStyle    string   `json:"authStyle,omitempty"` // 怎么把客户端密钥交给授权服务器：basic、post 或 none
	Scopes       []string `json:"scopes,omitempty"`
	Resource     string   `json:"resource,omitempty"`    // 令牌要用在哪个服务上。第三方 MCP server 就填它的地址
	CheckIssuer  bool     `json:"checkIssuer,omitempty"` // 授权服务器说它会在回答里写明自己是谁
	Internal     bool     `json:"internal,omitempty"`    // 授权服务器在公司内网
}

// Service 为每次下游调用准备凭证。
type Service struct {
	db               *store.Store
	base             string
	public, internal *http.Client
	current          atomic.Pointer[current]
	refreshing       singleflight.Group

	mu     sync.Mutex
	tokens map[int64]token // client 类换来的令牌
}

func New(db *store.Store, base string, public, internal *http.Client) *Service {
	s := &Service{db: db, base: base, public: public, internal: internal, tokens: map[int64]token{}}
	s.current.Store(&current{})
	return s
}

// Config 是运行时要用的全部凭证配置。密钥还是加密的，所以可以存进磁盘快照。
type Config struct {
	Credentials []Sealed         `json:"credentials"`
	Keys        []SigningKey     `json:"keys"`
	Sources     map[string]int64 `json:"sources"` // 服务 → 用哪份凭证
}

// Sealed 是带着加密密钥的凭证。
type Sealed struct {
	Credential
	Secret []byte `json:"secret"`
}

type current struct {
	creds   map[int64]*live
	sources map[string]int64
	keys    keyring
}

type live struct {
	Credential
	secret string
}

// Load 从库里读出配置。
func (s *Service) Load(ctx context.Context) (Config, error) {
	c := Config{Sources: map[string]int64{}}
	var err error
	if c.Credentials, err = store.All[Sealed](ctx, s.db, `select `+columns+`, c.secret from credentials c order by c.id`); err != nil {
		return c, err
	}
	if c.Keys, err = store.All[SigningKey](ctx, s.db, `select kid, private, created_at from signing_keys order by created_at`); err != nil {
		return c, err
	}
	links, err := store.All[struct{ ID, Credential int64 }](ctx, s.db, `select id, credential_id as credential from sources where credential_id is not null`)
	for _, l := range links {
		c.Sources[strconv.FormatInt(l.ID, 10)] = l.Credential
	}
	return c, err
}

// Use 换上一份新配置，立即生效。某一份解不开，不影响其他的。
func (s *Service) Use(c Config) error {
	next := &current{creds: map[int64]*live{}, sources: c.Sources}
	var errs []error
	for _, sealed := range c.Credentials {
		l, err := s.open(sealed)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		next.creds[l.ID] = l
	}
	var err error
	if next.keys, err = s.openKeys(c.Keys); err != nil {
		errs = append(errs, err)
	}
	s.current.Store(next)
	s.mu.Lock()
	clear(s.tokens) // 客户端密钥可能换了
	s.mu.Unlock()
	return errors.Join(errs...)
}

func (s *Service) open(c Sealed) (*live, error) {
	l := &live{Credential: c.Credential}
	if c.Secret != nil {
		if err := s.db.Unseal(store.ForCredential(c.ID), c.Secret, &l.secret); err != nil {
			return nil, fmt.Errorf("凭证 %s：%w", c.Name, err)
		}
	}
	return l, nil
}

// Credentials 给网关核心用：为一次下游调用准备凭证。
func (s *Service) Credentials(ctx context.Context, c gateway.Caller, _ string, t gateway.Tool) (gateway.Credential, error) {
	cur := s.current.Load()
	id, ok := cur.sources[t.Source]
	if !ok {
		return gateway.Credential{}, nil
	}
	l := cur.creds[id]
	if l == nil {
		return gateway.Credential{}, errors.New("读取凭证失败，请查看启动日志中的解密错误")
	}
	if !covers(l.Hosts, t.Host) {
		return gateway.Credential{}, fmt.Errorf("凭证%q的目标主机不包含 %s", l.Name, t.Host)
	}
	return s.build(ctx, l, c, t.Host)
}

// covers 报告凭证能不能发给这台主机。*.example.com 表示它下面的全部主机，端口写 * 表示任意端口。
func covers(hosts []string, host string) bool {
	host = strings.ToLower(host)
	name, port := splitPort(host)
	plain := !strings.ContainsFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_')
	})
	return slices.ContainsFunc(hosts, func(h string) bool {
		if h == host {
			return true
		}
		// 主机名里不能有别的字符。gRPC 的地址可以写成 dns://别人的DNS/orders.example.com，只看结尾会上当。
		wantName, wantPort := splitPort(h)
		if !plain || wantPort != "*" && wantPort != port {
			return false
		}
		if under, ok := strings.CutPrefix(wantName, "*"); ok {
			return len(name) > len(under) && strings.HasSuffix(name, under)
		}
		return wantName == name
	})
}

func splitPort(host string) (name, port string) {
	if i := strings.LastIndexByte(host, ':'); i > strings.LastIndexByte(host, ']') {
		return host[:i], host[i+1:]
	}
	return host, ""
}

// okHost 检查允许发送的地址。* 只能是最前面的一段，或者端口。
func okHost(h string) bool {
	name, port := splitPort(h)
	name = strings.TrimPrefix(name, "*.")
	return name != "" && !strings.HasPrefix(name, ".") && !strings.Contains(name, "*") && (port == "*" || !strings.Contains(port, "*"))
}

// build 按凭证的种类准备好要带的东西。host 是要发去的主机。
func (s *Service) build(ctx context.Context, l *live, c gateway.Caller, host string) (gateway.Credential, error) {
	switch l.Kind {
	case Header:
		return gateway.Credential{Header: http.Header{http.CanonicalHeaderKey(l.Settings.Name): {l.Settings.Prefix + l.secret}}}, nil
	case Query:
		return gateway.Credential{Query: url.Values{l.Settings.Name: {l.secret}}}, nil
	case JWT:
		name, _ := splitPort(host)
		signed, err := s.forBackend(strings.ReplaceAll(l.Settings.Audience, "{host}", name), c)
		return bearer(l, signed), err
	case Client:
		access, err := s.clientToken(ctx, l)
		return bearer(l, access), err
	case User:
		if c.Alone() {
			return gateway.Credential{}, gateway.ErrNoUser
		}
		access, err := s.userToken(ctx, l, c.ID)
		return bearer(l, access), err
	}
	return gateway.Credential{}, fmt.Errorf("凭证类型%q无效", l.Kind)
}

func bearer(l *live, value string) gateway.Credential {
	name, prefix := l.Settings.Name, l.Settings.Prefix
	if name == "" {
		name, prefix = "Authorization", "Bearer "
	}
	return gateway.Credential{Header: http.Header{http.CanonicalHeaderKey(name): {prefix + value}}}
}

// Rejected 在后端不认凭证时调用，作废它。返回真表示可以重新取一份重试。
func (s *Service) Rejected(ctx context.Context, c gateway.Caller, t gateway.Tool, used gateway.Credential) bool {
	cur := s.current.Load()
	l := cur.creds[cur.sources[t.Source]]
	if l == nil {
		return false
	}
	same := func(access string) bool {
		want, _ := json.Marshal(bearer(l, access))
		got, _ := json.Marshal(gateway.Credential{Header: used.Header, Query: used.Query})
		return string(want) == string(got)
	}
	switch l.Kind {
	case Client:
		s.mu.Lock()
		defer s.mu.Unlock()
		if same(s.tokens[l.ID].Access) {
			delete(s.tokens, l.ID)
		}
		return true
	case User:
		return s.rejectConnection(ctx, l, c.ID, same) == nil
	}
	return false // 固定的密钥重新取也还是同一个；刚签的令牌都不认，再签一个也没用
}

// ForImport 为读接口定义准备凭证。
//
// 接口定义可能放在别处，例如公开的代码仓库。主机不在允许的范围内就不带凭证，这不算错。
// 每个用户各自授权的凭证，要指定用谁的授权去读。
func (s *Service) ForImport(ctx context.Context, id *int64, host string, user *int64) (gateway.Credential, error) {
	if id == nil {
		return gateway.Credential{}, nil
	}
	sealed, err := store.One[Sealed](ctx, s.db, `select `+columns+`, c.secret from credentials c where c.id = $1`, *id)
	if errors.Is(err, store.ErrNone) {
		return gateway.Credential{}, store.Problemf(400, "该凭证不存在")
	} else if err != nil {
		return gateway.Credential{}, err
	}
	l, err := s.open(sealed)
	if err != nil {
		return gateway.Credential{}, err
	}
	if !covers(l.Hosts, host) {
		return gateway.Credential{}, nil
	}
	c := gateway.Caller{User: "mcp-gateway"}
	if l.Kind == User {
		if user == nil {
			return gateway.Credential{}, store.Problemf(400, "该凭证为用户授权类型，请选择获取接口定义时使用的授权")
		}
		c.ID = *user
	}
	cred, err := s.build(ctx, l, c, host)
	if need := (*gateway.NeedsLogin)(nil); errors.As(err, &need) {
		return cred, &store.Problem{Status: 409, Text: fmt.Sprintf("暂未授权%q，请授权后重试", l.Name), Data: map[string]any{"connect": l.ID}}
	}
	return cred, err
}

// HostOf 从服务的地址里取出主机，写法和 Tool.Host 一致。gRPC 的地址本来就是主机。
func HostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return strings.TrimSpace(raw)
}
