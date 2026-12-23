package identity

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

const (
	accessPrefix  = "mgw_" // agent 用的令牌。固定的开头方便扫描工具发现泄露的令牌
	refreshPrefix = "mgr_"
)

// Token 是一个用户手里的令牌，或一个客户端拿到的授权。令牌本身只在建的时候给看一次。
type Token struct {
	ID        int64      `json:"id"`
	Kind      string     `json:"kind"`
	Name      string     `json:"name"`
	ClientID  *string    `json:"clientId"`
	Resource  *string    `json:"resource"`
	Servers   []string   `json:"servers"`
	ExpiresAt time.Time  `json:"expiresAt"`
	UsedAt    *time.Time `json:"usedAt"`
	CreatedAt time.Time  `json:"createdAt"`
}

// Tokens 列出一个人的令牌。客户端的授权不管换过几次令牌，都只算一条。
func (s *Service) Tokens(ctx context.Context, user int64) ([]Token, error) {
	return store.All[Token](ctx, s.db, `
		select id, kind, name, client_id, resource, servers, expires_at, used_at, created_at from (
			select distinct on (coalesce(grant_id, id::text)) id, kind, name, client_id, resource, servers,
				max(expires_at) over g as expires_at,
				max(used_at) filter (where kind <> 'refresh') over g as used_at,
				min(created_at) over g as created_at
			from tokens where user_id = $1
			window g as (partition by coalesce(grant_id, id::text))
			order by coalesce(grant_id, id::text), kind desc, id desc
		) t order by created_at desc`, user)
}

// CreateToken 给自己建一个令牌。servers 为空表示不限定 server。
func (s *Service) CreateToken(ctx context.Context, u *User, name string, servers []string, days int) (string, error) {
	if name = cleanLabel(name, ""); name == "" {
		return "", store.Problemf(400, "请填写令牌名称")
	}
	if days < 1 || days > 365 {
		return "", store.Problemf(400, "有效期需在1到365天之间")
	}
	if len(servers) == 0 {
		servers = nil
	}
	token := accessPrefix + rand.Text()
	return token, s.db.Tx(ctx, func(tx pgx.Tx) error {
		missing, err := store.All[struct{ Slug string }](ctx, tx, `select slug from unnest($1::text[]) slug where slug <> $2 and slug not in (select servers.slug from servers)`, servers, gateway.DiscoverSlug)
		if err != nil {
			return err
		}
		if len(missing) > 0 { // 多半是打错了，建出来的令牌哪儿都用不了
			return store.Problemf(400, "MCP Server %q 不存在", missing[0].Slug)
		}
		_, err = tx.Exec(ctx, `insert into tokens (hash, user_id, kind, name, servers, expires_at) values ($1, $2, 'personal', $3, $4, now() + make_interval(days => $5))`,
			digest(token), u.ID, name, servers, days)
		if err != nil {
			return err
		}
		return store.Record(ctx, tx, u.Name, "创建令牌", name, map[string]any{"servers": servers, "days": days})
	})
}

// RevokeToken 撤销自己的一个令牌；如果是客户端的授权，就整个撤掉。
func (s *Service) RevokeToken(ctx context.Context, u *User, id int64) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		name, err := store.Value[string](ctx, tx, `select name from tokens where id = $1 and user_id = $2`, id, u.ID)
		if errors.Is(err, store.ErrNone) {
			return store.Problemf(404, "该令牌不存在")
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from tokens where id = $1 or grant_id = (select grant_id from tokens where id = $1)`, id); err != nil {
			return err
		}
		if err := store.Record(ctx, tx, u.Name, "吊销令牌", name, nil); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.AuthChanged)
	})
}

const (
	tokenFresh = 30 * time.Second // 验过的令牌，这么久之内不再查库
	tokenGrace = time.Hour        // 数据库连不上时，验过的令牌最多还能用这么久
)

// known 是查库得到的令牌和它的主人。
type known struct {
	Kind      string
	Agent     string
	Chain     []string `db:"-"` // 网关和公司签的令牌才有：经过了哪些智能体
	Resource  *string
	Servers   []string
	ExpiresAt time.Time
	UserID    int64
	UserName  string
	Roles     []string
}

type tokenCache struct {
	mu   sync.Mutex
	m    map[string]cachedToken
	down time.Time // 数据库刚出过错，在这之前先不去查，免得每个请求都等到超时
}

type cachedToken struct {
	known
	at time.Time
}

// lookup 先看缓存，过时了再用 load 查。查库出错时，最近验过的还能接着用一阵。
func (c *tokenCache) lookup(key string, load func() (known, error)) (known, error) {
	c.mu.Lock()
	hit, ok := c.m[key]
	age, down := time.Since(hit.at), time.Now().Before(c.down)
	c.mu.Unlock()
	if ok && age < tokenFresh {
		return hit.known, nil
	}
	err := gateway.ErrUnavailable
	var k known
	if !down {
		k, err = load()
	}
	var refused *store.Problem
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case err == nil:
		if c.m == nil || len(c.m) > 50_000 {
			c.m = map[string]cachedToken{}
		}
		c.m[key] = cachedToken{k, time.Now()}
		return k, nil
	case errors.As(err, &refused):
		delete(c.m, key)
		return k, err
	case errors.Is(err, context.Canceled):
		return k, err
	}
	if !down {
		c.down = time.Now().Add(5 * time.Second)
	}
	if ok && age < tokenGrace {
		return hit.known, nil
	}
	return k, fmt.Errorf("%w：%w", gateway.ErrUnavailable, err)
}

// Forget 清空缓存。令牌被撤销、用户被停用时调用，让它立即生效。
func (s *Service) Forget() {
	s.tokens.mu.Lock()
	defer s.tokens.mu.Unlock()
	s.tokens.m, s.tokens.down = nil, time.Time{}
}

// Verify 给网关核心用：验证令牌，并确认它是签发给 resource 的。
func (s *Service) Verify(ctx context.Context, token, resource string) (gateway.Caller, time.Time, error) {
	if !strings.HasPrefix(token, accessPrefix) {
		if said, err := peek(token); err != nil {
			return gateway.Caller{}, time.Time{}, errors.New("令牌无效")
		} else if said.Issuer == s.base {
			return s.verifyOwn(ctx, token, resource)
		} else if s.oidc == nil {
			return gateway.Caller{}, time.Time{}, errors.New("令牌无效")
		}
		return s.verifyJWT(ctx, token, resource)
	}
	k, err := s.stored(ctx, token)
	if err != nil {
		return gateway.Caller{}, time.Time{}, err
	}
	slug := s.slug(resource)
	if k.Resource != nil && *k.Resource != resource || k.Servers != nil && slug != gateway.DiscoverSlug && !slices.Contains(k.Servers, slug) {
		return gateway.Caller{}, time.Time{}, errors.New("令牌不适用于该 MCP Server")
	}
	return gateway.Caller{ID: k.UserID, User: k.UserName, Agent: k.Agent, Roles: k.Roles, Servers: k.Servers}, k.ExpiresAt, nil
}

// stored 查出存在库里的令牌：自己添加的，或用户登录后授权给智能体的。
func (s *Service) stored(ctx context.Context, token string) (known, error) {
	hash := digest(token)
	k, err := s.tokens.lookup(string(hash), func() (known, error) {
		k, err := store.One[known](ctx, s.db, `
			with t as (update tokens set used_at = now() where hash = $1 and kind <> 'refresh' and expires_at > now() returning *)
			select t.kind, t.name as agent, t.resource, t.servers, t.expires_at, u.id as user_id, u.name as user_name,
				array(select distinct unnest(u.roles || u.claim_roles)) as roles
			from t join users u on u.id = t.user_id left join agents a on a.id = t.client_id
			where not u.disabled and not coalesce(a.disabled, false)`, hash)
		if errors.Is(err, store.ErrNone) {
			return k, store.Problemf(401, "令牌无效、已过期或已吊销")
		}
		return k, err
	})
	if err == nil && time.Now().After(k.ExpiresAt) {
		err = errors.New("令牌已过期")
	}
	return k, err
}

// slug 从 server 的地址里取出它的名字。不是这个网关的地址就返回空。
func (s *Service) slug(resource string) string {
	rest, ok := strings.CutPrefix(resource, s.base+"/")
	slug, ok2 := strings.CutSuffix(rest, "/mcp")
	if !ok || !ok2 || strings.Contains(slug, "/") {
		return ""
	}
	return slug
}
