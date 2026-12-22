// Package confirm 保证需要用户本人同意的操作，只在同意之后执行，而且只执行一次。
package confirm

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

const (
	askTTL     = 10 * time.Minute // 确认页多久不处理就作废
	approveTTL = 5 * time.Minute  // 同意之后，多久之内要执行
)

// Service 处理网页上的确认，以及一次性的编号。
type Service struct {
	db   *store.Store
	base string
}

func New(db *store.Store, base string) *Service { return &Service{db, base} }

// Once 报告 id 是不是第一次出现。所有副本共用一张表。
func (s *Service) Once(ctx context.Context, id string, ttl time.Duration) (bool, error) {
	tag, err := s.db.Exec(ctx, `insert into once (id, expires_at) values ($1, now() + $2::interval) on conflict do nothing`, id, ttl)
	return tag.RowsAffected() == 1, err
}

// Approve 查用户同意了没有。同意过就用掉这次同意；还没问过就建一个确认页。
func (s *Service) Approve(ctx context.Context, a gateway.Approval) (page string, err error) {
	h := sha256.New()
	json.NewEncoder(h).Encode([]any{a.Caller.Agent, append([]string{}, a.Caller.Via...), a.Server, a.Tool, a.Digest[:]})
	digest := h.Sum(nil)
	found, err := store.One[struct{ ID, Status string }](ctx, s.db, `select id, status from confirmations
		where user_id = $1 and digest = $2 and not used and expires_at > now() order by status = 'pending', created_at desc limit 1`, a.Caller.ID, digest)
	if errors.Is(err, store.ErrNone) {
		return s.ask(ctx, a, digest)
	} else if err != nil {
		return "", err
	}
	if found.Status == "pending" {
		return s.page(found.ID), nil
	}
	tag, err := s.db.Exec(ctx, `update confirmations set used = true where id = $1 and not used`, found.ID)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 0 { // 同时来了两个一样的调用，被另一个抢先用掉了
		return s.ask(ctx, a, digest)
	}
	if found.Status == "declined" {
		return "", gateway.ErrDeclined
	}
	return "", nil
}

func (s *Service) ask(ctx context.Context, a gateway.Approval, digest []byte) (string, error) {
	id := rand.Text()
	sealed, err := s.db.Seal(store.ForConfirmation(id), a.Args)
	if err != nil {
		return "", err
	}
	_, err = s.db.Exec(ctx, `insert into confirmations (id, user_id, agent, via, server, tool, args, digest, expires_at) values ($1, $2, $3, $4, $5, $6, $7, $8, now() + $9::interval)`,
		id, a.Caller.ID, a.Caller.Agent, append([]string{}, a.Caller.Via...), a.Server, a.Tool, sealed, digest, askTTL)
	return s.page(id), err
}

func (s *Service) page(id string) string { return s.base + "/confirm/" + id }

// Request 是给用户看的确认内容。
type Request struct {
	ID        string
	UserID    int64
	Agent     string
	Via       []string // 在这个智能体之前，还经过了哪些
	Server    string
	Tool      string
	Args      []byte
	Status    string
	CreatedAt time.Time
}

// Get 取出要确认的内容。只给本人看。
func (s *Service) Get(ctx context.Context, id string, user int64) (*Request, error) {
	r, err := store.One[Request](ctx, s.db, `select id, user_id, agent, via, server, tool, args, status, created_at from confirmations where id = $1 and expires_at > now()`, id)
	if errors.Is(err, store.ErrNone) {
		return nil, store.Problemf(404, "确认已失效，请返回客户端重新发起")
	} else if err != nil {
		return nil, err
	}
	if r.UserID != user {
		return nil, store.Problemf(403, "该链接属于其他用户")
	}
	var args json.RawMessage
	if err := s.db.Unseal(store.ForConfirmation(id), r.Args, &args); err != nil {
		return nil, fmt.Errorf("读取确认内容：%w", err)
	}
	r.Args = args
	return &r, nil
}

// Decide 记下用户的决定。只能决定一次。
func (s *Service) Decide(ctx context.Context, id string, user int64, approve bool) error {
	status := "declined"
	if approve {
		status = "approved"
	}
	tag, err := s.db.Exec(ctx, `update confirmations set status = $3, decided_at = now(), expires_at = now() + $4::interval
		where id = $1 and user_id = $2 and status = 'pending' and expires_at > now()`, id, user, status, approveTTL)
	if err == nil && tag.RowsAffected() == 0 {
		return store.Problemf(409, "确认已失效或已处理")
	}
	return err
}
