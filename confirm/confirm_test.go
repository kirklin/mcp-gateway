package confirm

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
	"mcp-gateway/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

func setup(t *testing.T) (*Service, gateway.Approval) {
	t.Parallel()
	db := storetest.New(t)
	id, err := store.Value[int64](t.Context(), db, `insert into users (name) values ('alice') returning id`)
	if err != nil {
		t.Fatal(err)
	}
	return New(db, "https://mcp.example.com"), gateway.Approval{Caller: gateway.Caller{ID: id, User: "alice", Agent: "bot"}, Server: "orders", Tool: "refund", Args: []byte(`{"amount":100}`), Digest: [32]byte{1}}
}

func status(err error) int {
	var p *store.Problem
	if errors.As(err, &p) {
		return p.Status
	}
	return 0
}

func TestOnce(t *testing.T) {
	s, _ := setup(t)
	var firsts atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if first, err := s.Once(t.Context(), "x", time.Minute); err != nil {
				t.Error(err)
			} else if first {
				firsts.Add(1)
			}
		})
	}
	wg.Wait()
	if firsts.Load() != 1 {
		t.Errorf("同一个编号只能有一次是第一次，得到 %d 次", firsts.Load())
	}
}

func TestApprove(t *testing.T) {
	s, a := setup(t)
	ctx := t.Context()
	page := func(a gateway.Approval) string {
		t.Helper()
		p, err := s.Approve(ctx, a)
		if err != nil || !strings.HasPrefix(p, "https://mcp.example.com/confirm/") {
			t.Fatalf("应该给出确认页：%q %v", p, err)
		}
		return strings.TrimPrefix(p, "https://mcp.example.com/confirm/")
	}
	id := page(a)
	if page(a) != id {
		t.Error("还没处理之前，同一个操作应该是同一个确认页")
	}
	r, err := s.Get(ctx, id, a.Caller.ID)
	if err != nil || string(r.Args) != `{"amount":100}` || r.Tool != "refund" || r.Status != "pending" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.Get(ctx, id, a.Caller.ID+1); status(err) != 403 {
		t.Errorf("别人不能看：%v", err)
	}
	if err := s.Decide(ctx, id, a.Caller.ID+1, true); status(err) != 409 {
		t.Errorf("别人不能替他同意：%v", err)
	}
	if err := s.Decide(ctx, id, a.Caller.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Decide(ctx, id, a.Caller.ID, false); status(err) != 409 {
		t.Errorf("只能决定一次：%v", err)
	}
	for name, change := range map[string]func(*gateway.Approval){
		"换了参数":     func(a *gateway.Approval) { a.Digest = [32]byte{2} },
		"换了工具":     func(a *gateway.Approval) { a.Tool = "delete" },
		"换了 agent": func(a *gateway.Approval) { a.Caller.Agent = "evil" },
		"换了调用链":    func(a *gateway.Approval) { a.Caller.Via = []string{"@planner"} },
	} {
		other := a
		change(&other)
		if page(other) == id {
			t.Errorf("%s，不能用原来的同意", name)
		}
	}

	far := a
	far.Caller.Via = []string{"@planner", "@helper"}
	if r, err := s.Get(ctx, page(far), a.Caller.ID); err != nil || !slices.Equal(r.Via, far.Caller.Via) {
		t.Errorf("要让用户看到经过了谁：%+v %v", r, err)
	}

	// 同意一次只能执行一次，哪怕同时来很多个。
	var done atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if p, err := s.Approve(ctx, a); err != nil {
				t.Error(err)
			} else if p == "" {
				done.Add(1)
			}
		})
	}
	wg.Wait()
	if done.Load() != 1 {
		t.Errorf("同意一次，执行了 %d 次", done.Load())
	}
}

func TestDecline(t *testing.T) {
	s, a := setup(t)
	ctx := t.Context()
	p, _ := s.Approve(ctx, a)
	id := strings.TrimPrefix(p, "https://mcp.example.com/confirm/")
	if err := s.Decide(ctx, id, a.Caller.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(ctx, a); !errors.Is(err, gateway.ErrDeclined) {
		t.Errorf("拒绝了要说清楚：%v", err)
	}
	if again, err := s.Approve(ctx, a); err != nil || again == p || again == "" {
		t.Errorf("之后再来，是一次新的确认：%q %v", again, err)
	}
	if _, err := s.db.Exec(ctx, `update confirmations set expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, id, a.Caller.ID); status(err) != 404 {
		t.Errorf("过期的确认不能再处理：%v", err)
	}
}
