package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Sealer 加密要存进数据库或交给浏览器保管的东西。
//
// 可以有几把钥匙：第一把用来加密，其余的只用来解开旧数据，这样换钥匙时不用停机。
type Sealer struct{ keys []cipher.AEAD }

// ParseSecrets 解析主密钥：一把或几把用逗号隔开的 32 字节密钥，base64 编码。
func ParseSecrets(s string) ([][]byte, error) {
	var out [][]byte
	for part := range strings.SplitSeq(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(part)
		if err != nil || len(raw) != 32 {
			return nil, errors.New("密钥格式错误，请使用 gateway keygen 生成")
		}
		out = append(out, raw)
	}
	if len(out) == 0 {
		return nil, errors.New("未设置，请使用 gateway keygen 生成")
	}
	return out, nil
}

// Derive 从主密钥派生出专门给 purpose 用的密钥，各处用的密钥就互不相同。
func Derive(secret []byte, purpose string) []byte {
	key, err := hkdf.Key(sha256.New, secret, nil, "mcp-gateway "+purpose, 32)
	if err != nil {
		panic(err) // 只有长度不合理才会出错
	}
	return key
}

func NewSealer(secrets ...[]byte) *Sealer {
	s := &Sealer{}
	for _, secret := range secrets {
		block, err := aes.NewCipher(Derive(secret, "store"))
		if err != nil {
			panic(err)
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			panic(err)
		}
		s.keys = append(s.keys, aead)
	}
	return s
}

// Seal 加密 v。purpose 说明它是什么、属于谁，解密时必须一样：
// 就算有人能改数据库，也没法把一个人的令牌挪给另一个人用。
func (s *Sealer) Seal(purpose string, v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return s.keys[0].Seal(nil, nil, raw, []byte(purpose)), nil
}

// Unseal 解密到 v。
func (s *Sealer) Unseal(purpose string, sealed []byte, v any) error {
	for _, k := range s.keys {
		if raw, err := k.Open(nil, nil, sealed, []byte(purpose)); err == nil {
			return json.Unmarshal(raw, v)
		}
	}
	return errors.New("解密失败，GATEWAY_SECRETS 已更换，或数据已被篡改")
}

// 各种密文的用途。
func ForCredential(id int64) string         { return fmt.Sprint("credential ", id) }
func ForConnection(user, cred int64) string { return fmt.Sprint("connection ", user, " ", cred) }
func ForSigningKey(kid string) string       { return "signing-key " + kid }
func ForConfirmation(id string) string      { return "confirmation " + id }

// Rekey 用第一把钥匙把所有密文重新加密一遍。做完之后，旧钥匙就可以从 GATEWAY_SECRETS 里去掉。
func (s *Store) Rekey(ctx context.Context) (n int, err error) {
	type row struct {
		A, B   int64
		Kid    string
		Sealed []byte
	}
	err = s.Tx(ctx, func(tx pgx.Tx) error {
		for _, t := range []struct {
			query, update string
			purpose       func(row) string
		}{
			{`select id a, 0::bigint b, '' kid, secret sealed from credentials where secret is not null for update`,
				`update credentials set secret = $1 where id = $2 and $3::bigint = 0 and $4 = ''`, func(r row) string { return ForCredential(r.A) }},
			{`select user_id a, credential_id b, '' kid, token sealed from connections for update`,
				`update connections set token = $1 where user_id = $2 and credential_id = $3 and $4 = ''`, func(r row) string { return ForConnection(r.A, r.B) }},
			{`select 0::bigint a, 0::bigint b, kid, private sealed from signing_keys for update`,
				`update signing_keys set private = $1 where $2::bigint = 0 and $3::bigint = 0 and kid = $4`, func(r row) string { return ForSigningKey(r.Kid) }},
		} {
			rows, err := All[row](ctx, tx, t.query)
			if err != nil {
				return err
			}
			for _, r := range rows {
				var v json.RawMessage
				if err := s.Unseal(t.purpose(r), r.Sealed, &v); err != nil {
					return fmt.Errorf("%s：%w", t.purpose(r), err)
				}
				sealed, err := s.Seal(t.purpose(r), v)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, t.update, sealed, r.A, r.B, r.Kid); err != nil {
					return err
				}
				n++
			}
		}
		// 等着确认的操作十分钟就过期，不用重新加密，直接作废。
		_, err := tx.Exec(ctx, `delete from confirmations`)
		return err
	})
	return n, err
}
