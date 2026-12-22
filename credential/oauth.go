package credential

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

// token 是从授权服务器拿到的令牌。
type token struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh,omitempty"`
	Expires time.Time `json:"expires,omitzero"` // 零值表示对方没说什么时候过期
}

func (t token) fresh() bool {
	return t.Access != "" && (t.Expires.IsZero() || time.Until(t.Expires) > 30*time.Second)
}

// refused 是授权服务器明确拒绝，重试也没用。
type refused struct{ code, desc string }

func (e *refused) Error() string {
	_, detail := gateway.Refusal(e.code, e.desc)
	return "授权服务器已拒绝：" + detail
}

func (e *refused) problem(name string) error {
	why, _ := gateway.Refusal(e.code, e.desc)
	return store.Problemf(400, "授权%q失败：%s", name, why)
}

func (s *Service) client(internal bool) *http.Client {
	if internal {
		return s.internal
	}
	return s.public
}

// request 向授权服务器要令牌。
func (s *Service) request(ctx context.Context, l *live, form url.Values) (token, error) {
	if l.Settings.Resource != "" {
		form.Set("resource", l.Settings.Resource)
	}
	if l.Settings.AuthStyle != "basic" {
		form.Set("client_id", l.Settings.ClientID)
		if l.secret != "" {
			form.Set("client_secret", l.secret)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.Settings.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json") // 不写的话，GitHub 会回成表单格式
	if l.Settings.AuthStyle == "basic" {
		req.SetBasicAuth(url.QueryEscape(l.Settings.ClientID), url.QueryEscape(l.secret))
	}
	res, err := s.client(l.Settings.Internal).Do(req)
	if err != nil {
		return token{}, err
	}
	defer res.Body.Close()
	var out struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		TokenType        string `json:"token_type"`
		ExpiresIn        any    `json:"expires_in"` // 有的服务会写成字符串
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return token{}, err
	}
	bad := json.Unmarshal(raw, &out)
	switch {
	case out.Error != "": // 有的服务出错也回 200
		return token{}, &refused{out.Error, out.ErrorDescription}
	case res.StatusCode != 200:
		return token{}, fmt.Errorf("授权服务器返回 HTTP %d", res.StatusCode)
	case bad != nil || out.AccessToken == "": // 不把原文写进错误，里面可能有令牌
		return token{}, errors.New("授权服务器未返回令牌")
	case out.TokenType != "" && !strings.EqualFold(out.TokenType, "bearer"):
		return token{}, fmt.Errorf("暂不支持 %s 类型的令牌", out.TokenType)
	}
	t := token{Access: out.AccessToken, Refresh: out.RefreshToken}
	if n, err := strconv.ParseFloat(fmt.Sprint(out.ExpiresIn), 64); err == nil && n > 0 {
		t.Expires = time.Now().Add(time.Duration(n) * time.Second)
	}
	return t, nil
}

// once 让同一个键同时只有一次请求在路上，其他人等它的结果。第一个人走了，也不影响别人。
func (s *Service) once(ctx context.Context, key string, f func(context.Context) (string, error)) (string, error) {
	wait := s.refreshing.DoChan(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		return f(ctx)
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-wait:
		access, _ := r.Val.(string)
		return access, r.Err
	}
}

// clientToken 取服务间的令牌，快过期时换新的。各副本各拿各的。
func (s *Service) clientToken(ctx context.Context, l *live) (string, error) {
	s.mu.Lock()
	t := s.tokens[l.ID]
	s.mu.Unlock()
	if t.fresh() {
		return t.Access, nil
	}
	return s.once(ctx, fmt.Sprint("client ", l.ID), func(ctx context.Context) (string, error) {
		form := url.Values{"grant_type": {"client_credentials"}}
		if len(l.Settings.Scopes) > 0 {
			form.Set("scope", strings.Join(l.Settings.Scopes, " "))
		}
		if l.Settings.Audience != "" {
			form.Set("audience", l.Settings.Audience)
		}
		t, err := s.request(ctx, l, form)
		if err != nil {
			return "", err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.tokens[l.ID] = t
		return t.Access, nil
	})
}

// userToken 取一个用户在第三方的令牌，过期了就刷新。没授权过或刷新不了，返回 *gateway.NeedsLogin。
func (s *Service) userToken(ctx context.Context, l *live, user int64) (string, error) {
	t, err := s.connection(ctx, s.db, l, user, "")
	if err == nil && t.fresh() {
		return t.Access, nil
	}
	if errors.Is(err, store.ErrNone) || err == nil && t.Refresh == "" {
		return "", s.needsLogin(user, l.ID)
	} else if err != nil {
		return "", err
	}
	return s.once(ctx, fmt.Sprint("user ", l.ID, " ", user), func(ctx context.Context) (access string, err error) {
		var gone bool
		err = s.db.Tx(ctx, func(tx pgx.Tx) error {
			// 锁住这一行再刷新。很多服务的刷新令牌只能用一次，两个副本同时刷新，后一个会失败。
			t, err := s.connection(ctx, tx, l, user, " for update")
			if errors.Is(err, store.ErrNone) {
				gone = true
				return nil
			} else if err != nil {
				return err
			}
			if t.fresh() { // 等锁的时候，别的副本已经刷新好了
				access = t.Access
				return nil
			}
			next, err := s.request(ctx, l, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t.Refresh}})
			if no := (*refused)(nil); errors.As(err, &no) && no.code == "invalid_grant" {
				slog.Info("第三方授权已失效，需用户重新授权", "credential", l.Name, "user", user)
				gone = true
				_, err := tx.Exec(ctx, `delete from connections where user_id = $1 and credential_id = $2`, user, l.ID)
				return err
			} else if err != nil {
				return err
			}
			if next.Refresh == "" { // 没给新的，就是旧的还能接着用
				next.Refresh = t.Refresh
			}
			access = next.Access
			return s.keep(ctx, tx, l, user, next)
		})
		if err == nil && gone {
			err = s.needsLogin(user, l.ID)
		}
		return access, err
	})
}

func (s *Service) connection(ctx context.Context, db store.DB, l *live, user int64, lock string) (t token, err error) {
	sealed, err := store.Value[[]byte](ctx, db, `select token from connections where user_id = $1 and credential_id = $2`+lock, user, l.ID)
	if err != nil {
		return t, err
	}
	return t, s.db.Unseal(store.ForConnection(user, l.ID), sealed, &t)
}

func (s *Service) keep(ctx context.Context, db store.DB, l *live, user int64, t token) error {
	sealed, err := s.db.Seal(store.ForConnection(user, l.ID), t)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `insert into connections (user_id, credential_id, token) values ($1, $2, $3)
		on conflict (user_id, credential_id) do update set token = excluded.token, updated_at = now()`, user, l.ID, sealed)
	return err
}

// rejectConnection 把后端不认的那个令牌标成过期，下次取的时候就会去刷新。
func (s *Service) rejectConnection(ctx context.Context, l *live, user int64, same func(string) bool) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		t, err := s.connection(ctx, tx, l, user, " for update")
		if errors.Is(err, store.ErrNone) || err == nil && !same(t.Access) { // 已经换过了
			return nil
		} else if err != nil {
			return err
		}
		t.Access = ""
		return s.keep(ctx, tx, l, user, t)
	})
}

// ticket 是授权链接里的内容。它不能代替登录，只用来认出链接是给谁的。
type ticket struct {
	User, Credential int64
	Expires          time.Time
}

const ticketPurpose = "connect ticket"

func (s *Service) needsLogin(user, credential int64) error {
	sealed, err := s.db.Seal(ticketPurpose, ticket{user, credential, time.Now().Add(30 * time.Minute)})
	if err != nil {
		return err
	}
	return &gateway.NeedsLogin{URL: s.base + "/connect/" + base64.RawURLEncoding.EncodeToString(sealed)}
}

// OpenTicket 看授权链接是给谁的、要授权什么。打开它的人必须就是发起调用的人。
func (s *Service) OpenTicket(raw string, user int64) (*Credential, error) {
	sealed, err := base64.RawURLEncoding.DecodeString(raw)
	var t ticket
	if err != nil || s.db.Unseal(ticketPurpose, sealed, &t) != nil || time.Now().After(t.Expires) {
		return nil, store.Problemf(400, "链接已失效，请返回客户端重新发起")
	}
	if t.User != user {
		return nil, store.Problemf(403, "该链接属于其他用户。如非本人操作，请不要继续")
	}
	return s.connectable(t.Credential)
}

func (s *Service) connectable(id int64) (*Credential, error) {
	l := s.current.Load().creds[id]
	if l == nil || l.Kind != User {
		return nil, store.Problemf(404, "该服务不存在，可能已被管理员删除")
	}
	return &l.Credential, nil
}

// Flow 是第三方授权到一半的进度，加密后放在浏览器的 cookie 里。
type Flow struct {
	User, Credential int64
	State, Verifier  string
	Expires          time.Time
}

// Start 返回要让用户的浏览器跳去的第三方授权页。
func (s *Service) Start(user, credential int64) (string, Flow, error) {
	c, err := s.connectable(credential)
	if err != nil {
		return "", Flow{}, err
	}
	u, err := url.Parse(c.Settings.AuthorizeURL)
	if err != nil {
		return "", Flow{}, err
	}
	f := Flow{User: user, Credential: credential, State: rand.Text(), Verifier: oauth2.GenerateVerifier(), Expires: time.Now().Add(10 * time.Minute)}
	q := u.Query()
	for k, v := range map[string]string{
		"response_type": "code", "client_id": c.Settings.ClientID, "redirect_uri": s.callback(), "scope": strings.Join(c.Settings.Scopes, " "), "state": f.State,
		"code_challenge": oauth2.S256ChallengeFromVerifier(f.Verifier), "code_challenge_method": "S256", "resource": c.Settings.Resource,
	} {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), f, nil
}

func (s *Service) callback() string { return s.base + "/connect/callback" }

// Finish 处理第三方跳回来的请求，换到令牌并存好。
func (s *Service) Finish(ctx context.Context, actor string, user int64, f Flow, q url.Values) (*Credential, error) {
	if f.State == "" || f.User != user || time.Now().After(f.Expires) || subtle.ConstantTimeCompare([]byte(f.State), []byte(q.Get("state"))) != 1 {
		return nil, store.Problemf(400, "授权已失效，请重新授权")
	}
	c, err := s.connectable(f.Credential)
	if err != nil {
		return nil, err
	}
	l := s.current.Load().creds[f.Credential]
	if iss := q.Get("iss"); l.Settings.Issuer != "" && iss != l.Settings.Issuer && (iss != "" || l.Settings.CheckIssuer) {
		return nil, store.Problemf(400, "授权服务器与%q不符，已停止授权", c.Name)
	}
	if e := q.Get("error"); e != "" {
		return nil, (&refused{e, q.Get("error_description")}).problem(c.Name)
	}
	t, err := s.request(ctx, l, url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "redirect_uri": {s.callback()}, "code_verifier": {f.Verifier}})
	if no := (*refused)(nil); errors.As(err, &no) {
		slog.Warn("第三方服务授权失败", "credential", c.Name, "err", no)
		return nil, no.problem(c.Name)
	} else if err != nil {
		return nil, err
	}
	return c, s.db.Tx(ctx, func(tx pgx.Tx) error {
		if err := s.keep(ctx, tx, l, user, t); err != nil {
			return err
		}
		return store.Record(ctx, tx, actor, "授权第三方服务", c.Name, nil)
	})
}

// Connection 是一项第三方服务，以及这个用户有没有授权过。
type Connection struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Hosts       []string   `json:"hosts"`
	ConnectedAt *time.Time `json:"connectedAt"`
}

// Connections 列出一个用户可以授权的第三方服务。
func (s *Service) Connections(ctx context.Context, user int64) ([]Connection, error) {
	return store.All[Connection](ctx, s.db, `select c.id, c.name, c.hosts, n.created_at as connected_at
		from credentials c left join connections n on n.credential_id = c.id and n.user_id = $1 where c.kind = 'user' order by c.name`, user)
}

// Disconnect 删掉一个用户的授权，并尽量让第三方也作废它。
func (s *Service) Disconnect(ctx context.Context, actor string, user, credential int64) error {
	l := s.current.Load().creds[credential]
	if l == nil {
		return store.Problemf(404, "该服务不存在")
	}
	t, err := s.connection(ctx, s.db, l, user, "")
	if errors.Is(err, store.ErrNone) {
		return store.Problemf(404, "暂未授权")
	}
	if err == nil && l.Settings.RevokeURL != "" {
		s.revoke(ctx, l, t)
	}
	return s.db.Tx(ctx, func(tx pgx.Tx) error { // 解不开的旧令牌也要能删
		if _, err := tx.Exec(ctx, `delete from connections where user_id = $1 and credential_id = $2`, user, credential); err != nil {
			return err
		}
		return store.Record(ctx, tx, actor, "撤销第三方授权", l.Name, nil)
	})
}

func (s *Service) revoke(ctx context.Context, l *live, t token) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	form := url.Values{"token": {t.Access}}
	if t.Refresh != "" {
		form.Set("token", t.Refresh)
	}
	if l.Settings.AuthStyle != "basic" {
		form.Set("client_id", l.Settings.ClientID)
		if l.secret != "" {
			form.Set("client_secret", l.secret)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.Settings.RevokeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if l.Settings.AuthStyle == "basic" {
		req.SetBasicAuth(url.QueryEscape(l.Settings.ClientID), url.QueryEscape(l.secret))
	}
	res, err := s.client(l.Settings.Internal).Do(req)
	if err != nil {
		slog.Warn("通知第三方吊销令牌失败，网关中的令牌已删除", "credential", l.Name, "err", err)
		return
	}
	res.Body.Close()
}

// cleanScopes 去掉空的和重复的。
func cleanScopes(in []string) []string {
	var out []string
	for _, v := range in {
		for _, s := range strings.Fields(v) {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}
