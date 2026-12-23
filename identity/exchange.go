package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4/jwt"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

// 这个文件管智能体之间的接力：用户 → 智能体甲 → 智能体乙 → MCP Server。
//
// 每走一步都来换一个新令牌，令牌只能用在下一步，并且写着前面经过了谁。这样甲不能拿着给乙的
// 令牌去调用工具，乙也瞒不住是甲让它来的。出了事，看一条记录就知道整条路。

const (
	grantExchange = "urn:ietf:params:oauth:grant-type:token-exchange" // RFC 8693
	typeAccess    = "urn:ietf:params:oauth:token-type:access_token"
	typeID        = "urn:ietf:params:oauth:token-type:id_token"
	typeJWT       = "urn:ietf:params:oauth:token-type:jwt"

	callTTL  = 5 * time.Minute // 用来调用工具的令牌
	maxChain = 8               // 最多经过几个智能体，防止互相叫来叫去停不下来
)

// Keys 是网关自己的签名密钥。
type Keys interface {
	Sign(typ, audience, subject string, ttl time.Duration, extra any) (string, error)
	Verify(token string, extra any) (typ string, std jwt.Claims, err error)
}

// target 是新令牌要用在哪儿，以及能用多久。
func (s *Service) target(ctx context.Context, f url.Values) (string, time.Duration, error) {
	var all []string
	for _, v := range append(slices.Clone(f["resource"]), f["audience"]...) {
		if v = strings.TrimSuffix(v, "/"); v != "" && !slices.Contains(all, v) {
			all = append(all, v)
		}
	}
	bad := &refusal{"invalid_target", "resource 需为 MCP Server 的端点或智能体的地址"}
	if len(all) != 1 {
		return "", 0, bad
	}
	if slug := s.slug(all[0]); slug != "" && (slug == gateway.DiscoverSlug || s.known(slug)) {
		return all[0], callTTL, nil
	}
	id, ok := strings.CutPrefix(all[0], gateway.AgentURL(s.base, ""))
	if !ok {
		return "", 0, bad
	}
	found, err := store.Value[bool](ctx, s.db, `select exists (select 1 from agents where id = $1 and not disabled)`, id)
	if err != nil {
		return "", 0, err
	}
	if !found {
		return "", 0, bad
	}
	return all[0], gateway.HandoffTTL, nil
}

// alone 给独立运行的智能体签令牌，例如半夜跑的定时任务，背后没有用户。
func (s *Service) alone(ctx context.Context, a *Agent, f url.Values) (map[string]any, error) {
	if a == nil {
		return nil, &refusal{"invalid_client", "仅支持已注册的智能体"}
	}
	to, ttl, err := s.target(ctx, f)
	if err != nil {
		return nil, err
	}
	return s.sign(gateway.Caller{User: a.Name(), Agent: a.Name()}, to, ttl)
}

// exchange 用上一步的令牌换下一步的令牌。
func (s *Service) exchange(ctx context.Context, a *Agent, f url.Values) (map[string]any, error) {
	switch {
	case a == nil:
		return nil, &refusal{"invalid_client", "仅支持已注册的智能体"}
	case f.Get("actor_token") != "":
		return nil, &refusal{"invalid_request", "不支持 actor_token，委托方以客户端认证的身份为准"}
	case !slices.Contains([]string{typeAccess, typeID, typeJWT}, f.Get("subject_token_type")):
		return nil, &refusal{"invalid_request", "subject_token_type 无效"}
	case !slices.Contains([]string{"", typeAccess, typeJWT}, f.Get("requested_token_type")):
		return nil, &refusal{"invalid_request", "requested_token_type 无效"}
	}
	to, ttl, err := s.target(ctx, f)
	if err != nil {
		return nil, err
	}
	c, until, err := s.handed(ctx, a, f.Get("subject_token"))
	if refused := (*store.Problem)(nil); err != nil && !errors.As(err, &refused) && !errors.Is(err, gateway.ErrUnavailable) {
		slog.Warn("交换令牌时，收到的令牌无效", "agent", a.ID, "err", err)
		return nil, store.Problemf(400, "subject_token 无效或已过期")
	} else if err != nil {
		return nil, err
	}
	if len(c.Via) >= maxChain {
		return nil, store.Problemf(400, "委托链超过%d个智能体", maxChain)
	}
	c.Agent = a.Name()
	return s.sign(c, to, min(ttl, time.Until(until))) // 不能比上一步的活得久，否则可以一直续下去
}

func (s *Service) sign(c gateway.Caller, to string, ttl time.Duration) (map[string]any, error) {
	token, err := s.keys.Sign(gateway.AccessToken, to, c.User, ttl, struct {
		Client string         `json:"client_id"`
		Act    *gateway.Actor `json:"act"`
	}{strings.TrimPrefix(c.Agent, "@"), c.Actor()})
	return map[string]any{"access_token": token, "issued_token_type": typeAccess, "token_type": "Bearer", "expires_in": int(ttl.Seconds())}, err
}

// handed 验证上一步交过来的令牌。它必须是写给这个智能体的，否则谁捡到一个令牌都能来换。
// 返回替谁办事、之前经过了谁，以及令牌什么时候到期。
func (s *Service) handed(ctx context.Context, a *Agent, token string) (c gateway.Caller, until time.Time, err error) {
	wrong := store.Problemf(400, "subject_token 的受众不是该智能体")
	if strings.HasPrefix(token, accessPrefix) { // 用户在网关登录，授权给了它
		k, err := s.stored(ctx, token)
		if err != nil {
			return c, until, err
		}
		if k.Resource == nil || *k.Resource != gateway.AgentURL(s.base, a.ID) {
			return c, until, wrong
		}
		return gateway.Caller{ID: k.UserID, User: k.UserName}, k.ExpiresAt, nil
	}
	said, err := peek(token)
	if err != nil {
		return c, until, err
	}
	if said.Issuer == s.base { // 上一个智能体交给它的，或网关把它当成服务来调用时带去的
		_, to, chain, until, err := s.own(token)
		if err != nil {
			return c, until, err
		}
		if !to.Contains(gateway.AgentURL(s.base, a.ID)) {
			return c, until, wrong
		}
		k, err := s.present(ctx, said.Subject, chain)
		return gateway.Caller{ID: k.UserID, User: k.UserName, Via: k.Chain}, until, err
	}
	if s.oidc == nil {
		return c, until, errors.New("暂未接入企业 IdP")
	}
	// 用户用公司账号登录了这个智能体。
	t, who, err := s.company(ctx, token)
	if err != nil {
		return c, until, err
	}
	if !slices.ContainsFunc(t.Audience, func(v string) bool { return slices.Contains(a.Audiences, v) }) {
		return c, until, wrong
	}
	if len(who.chain) == 1 && !who.acted && slices.Contains(a.Audiences, who.chain[0]) {
		who.chain = nil // 令牌就是它自己登录拿到的
	}
	k, err := s.person(ctx, who)
	if err != nil {
		return c, until, err
	}
	if !who.acted { // 只知道是哪个应用替用户拿的令牌。没注册过的多半只是个网页，不算经手的智能体
		k.Chain = slices.DeleteFunc(slices.Clone(k.Chain), func(name string) bool { return !strings.HasPrefix(name, "@") })
	}
	return gateway.Caller{ID: k.UserID, User: k.UserName, Via: k.Chain}, t.Expiry, nil
}

// own 验证网关自己签的令牌，取出它写给谁、经过了谁。
func (s *Service) own(token string) (typ string, to jwt.Audience, chain []string, expires time.Time, err error) {
	var more struct {
		Act *gateway.Actor `json:"act"`
	}
	typ, std, err := s.keys.Verify(token, &more)
	if err != nil {
		return "", nil, nil, expires, err
	}
	if chain = more.Act.Chain(); len(chain) == 0 {
		return "", nil, nil, expires, errors.New("令牌中缺少智能体信息")
	}
	return typ, std.Audience, chain, std.Expiry.Time(), nil
}

// present 核对令牌里的用户和智能体现在还能不能用。令牌签出去就收不回来，所以每次都要核对。
func (s *Service) present(ctx context.Context, user string, chain []string) (known, error) {
	return s.tokens.lookup("own "+user+"\n"+strings.Join(chain, "\n"), func() (k known, err error) {
		if k.Chain, err = s.registered(ctx, chain); err != nil {
			return k, err
		}
		if k.UserName = user; strings.HasPrefix(user, "@") { // 智能体以机器身份调用。它自己就在链里，已经核对过
			if user != chain[0] {
				return k, store.Problemf(401, "令牌无效")
			}
			return k, nil
		}
		u, err := s.user(ctx, `u.name = $1 and not u.disabled`, user)
		if errors.Is(err, store.ErrNone) {
			return k, store.Problemf(401, "用户%q不存在或已停用", user)
		} else if err != nil {
			return k, err
		}
		k.UserID, k.Roles = u.ID, u.All()
		return k, nil
	})
}

// verifyOwn 验证智能体用来调用工具的令牌。
func (s *Service) verifyOwn(ctx context.Context, token, resource string) (gateway.Caller, time.Time, error) {
	typ, to, chain, expires, err := s.own(token)
	if err != nil {
		return gateway.Caller{}, expires, err
	}
	if typ != gateway.AccessToken || !to.Contains(resource) { // 发给服务和其他智能体的令牌，不能拿来调用工具
		return gateway.Caller{}, expires, errors.New("令牌不适用于该 MCP Server")
	}
	said, _ := peek(token)
	k, err := s.present(ctx, said.Subject, chain)
	if err != nil {
		return gateway.Caller{}, expires, err
	}
	last := len(k.Chain) - 1
	return gateway.Caller{ID: k.UserID, User: k.UserName, Agent: k.Chain[last], Via: k.Chain[:last], Roles: k.Roles}, expires, nil
}

// company 验证 企业 IdP 签的令牌。写给谁的由调用的人核对。
func (s *Service) company(ctx context.Context, token string) (*oidc.IDToken, claims, error) {
	op, err := s.oidc.get(ctx)
	if err != nil {
		return nil, claims{}, fmt.Errorf("%w：%w", gateway.ErrUnavailable, err)
	}
	t, err := op.VerifierContext(oidc.ClientContext(ctx, s.oidc.HTTP), &oidc.Config{SkipClientIDCheck: true}).Verify(ctx, token)
	if err != nil {
		return nil, claims{}, err
	}
	c, err := s.oidc.claims(t)
	return t, c, err
}

// person 找到公司令牌里的人和智能体。人第一次来就建一个。
func (s *Service) person(ctx context.Context, c claims) (known, error) {
	k, err := s.tokens.lookup("jwt "+c.subject+"\n"+strings.Join(c.chain, "\n"), func() (k known, err error) {
		if k.Chain, err = s.registered(ctx, c.chain); err != nil {
			return k, err
		}
		if k.UserID, err = s.ensure(ctx, c); err != nil {
			return k, err
		}
		u, err := s.user(ctx, `u.id = $1`, k.UserID)
		if err != nil {
			return k, err
		}
		k.UserName, k.Roles = u.Name, u.Roles
		return k, nil
	})
	k.Roles = union(k.Roles, c.roles)
	return k, err
}
