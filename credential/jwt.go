package credential

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

// SigningKey 是网关签令牌用的一把钥匙，私钥是加密的。
type SigningKey struct {
	Kid       string    `json:"kid"`
	Private   []byte    `json:"private"`
	CreatedAt time.Time `json:"createdAt"`
}

const (
	jwtTTL     = 2 * time.Minute
	keySettles = 10 * time.Minute // 新钥匙先公布一阵再用，等后端都读到它的公钥
	keyMaxAge  = 90 * 24 * time.Hour
)

type keyring struct {
	kid    string // 现在用哪把钥匙签
	key    *ecdsa.PrivateKey
	all    map[string]*ecdsa.PublicKey // 验证时，还没删掉的旧钥匙也认
	public []byte                      // JWKS，直接回给后端
}

func (s *Service) openKeys(keys []SigningKey) (keyring, error) {
	set := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{}}
	k := keyring{all: map[string]*ecdsa.PublicKey{}}
	var errs []error
	for _, row := range keys { // 从旧到新
		var der []byte
		if err := s.db.Unseal(store.ForSigningKey(row.Kid), row.Private, &der); err != nil {
			errs = append(errs, fmt.Errorf("签名密钥 %s：%w", row.Kid, err))
			continue
		}
		parsed, err := x509.ParsePKCS8PrivateKey(der)
		key, ok := parsed.(*ecdsa.PrivateKey)
		if err != nil || !ok {
			errs = append(errs, fmt.Errorf("签名密钥 %s 已损坏", row.Kid))
			continue
		}
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: &key.PublicKey, KeyID: row.Kid, Algorithm: "ES256", Use: "sig"})
		k.all[row.Kid] = &key.PublicKey
		if k.key == nil || time.Since(row.CreatedAt) > keySettles {
			k.kid, k.key = row.Kid, key
		}
	}
	var err error
	k.public, err = json.Marshal(set)
	return k, errors.Join(append(errs, err)...)
}

// forBackend 签一个给后端看的短期令牌。sub 是替谁办事，act 是经过了哪些智能体。
// 后端本身就是注册过的智能体时，它可以拿这个令牌接着往下换，所以用得久一点。
func (s *Service) forBackend(audience string, c gateway.Caller) (string, error) {
	typ, ttl := "JWT", jwtTTL
	if strings.HasPrefix(audience, gateway.AgentURL(s.base, "")) {
		typ, ttl = gateway.AccessToken, gateway.HandoffTTL
	}
	return s.Sign(typ, audience, c.User, ttl, struct {
		Act *gateway.Actor `json:"act,omitempty"`
	}{c.Actor()})
}

// Sign 用网关的钥匙签一个令牌。typ 说明它是做什么用的，验证时要对上，免得发给后端的令牌被人拿来调用工具。
func (s *Service) Sign(typ, audience, subject string, ttl time.Duration, extra any) (string, error) {
	k := s.current.Load().keys
	if k.key == nil {
		return "", errors.New("暂无签名密钥")
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: k.key}, (&jose.SignerOptions{}).WithType(jose.ContentType(typ)).WithHeader("kid", k.kid))
	if err != nil {
		return "", err
	}
	now := time.Now()
	return jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: s.base, Subject: subject, Audience: jwt.Audience{audience}, ID: rand.Text(),
		IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now.Add(-10 * time.Second)), Expiry: jwt.NewNumericDate(now.Add(ttl)),
	}).Claims(extra).Serialize()
}

// Verify 验证网关自己签的令牌，返回它的用途和写给谁的，其余内容填进 extra。
func (s *Service) Verify(token string, extra any) (typ string, std jwt.Claims, err error) {
	t, err := jwt.ParseSigned(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", std, err
	}
	key := s.current.Load().keys.all[t.Headers[0].KeyID]
	if key == nil {
		return "", std, errors.New("签名密钥不存在或已删除")
	}
	if err := t.Claims(key, &std, extra); err != nil {
		return "", std, err
	}
	typ, _ = t.Headers[0].ExtraHeaders[jose.HeaderType].(string)
	return typ, std, std.Validate(jwt.Expected{Issuer: s.base, Time: time.Now()})
}

// JWKS 公布公钥，后端用它验证网关签的令牌。
func (s *Service) JWKS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	if public := s.current.Load().keys.public; public != nil {
		w.Write(public)
		return
	}
	w.Write([]byte(`{"keys":[]}`))
}

// RotateKey 换一把新的签名密钥，旧的再留一天。force 为假时，只有没有钥匙或钥匙太旧才换。
func (s *Service) RotateKey(ctx context.Context, actor string, force bool) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(7203452)`); err != nil { // 几个副本同时检查，只换一次
			return err
		}
		newest, err := store.Value[*time.Time](ctx, tx, `select max(created_at) from signing_keys`)
		if err != nil {
			return err
		}
		if !force && newest != nil && time.Since(*newest) < keyMaxAge {
			return nil
		}
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return err
		}
		kid := rand.Text()[:12]
		sealed, err := s.db.Seal(store.ForSigningKey(kid), der)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into signing_keys (kid, private) values ($1, $2)`, kid, sealed); err != nil {
			return err
		}
		// 有了比它新、而且已经用了一天的钥匙，旧的才能删。
		if _, err := tx.Exec(ctx, `delete from signing_keys k where exists (select 1 from signing_keys n where n.created_at > k.created_at and n.created_at < now() - interval '1 day')`); err != nil {
			return err
		}
		if err := store.Record(ctx, tx, actor, "轮换签名密钥", kid, nil); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.ConfigChanged)
	})
}
