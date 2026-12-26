package main

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/gateway"
	"mcp-gateway/store"
)

// auditor 把调用日志攒一小批再写进数据库，不拖慢调用。写不进去的改写到日志里，不会丢。
type auditor struct {
	db     *store.Store
	events chan gateway.Event
	done   chan struct{}
	logged atomic.Int64 // 改写到日志里的有多少条
}

func newAuditor(db *store.Store) *auditor {
	a := &auditor{db: db, events: make(chan gateway.Event, 10000), done: make(chan struct{})}
	go a.run()
	return a
}

func (a *auditor) add(e gateway.Event) {
	select {
	case a.events <- e:
	default: // 数据库太慢，已经攒满了
		a.log(e)
	}
}

func (a *auditor) run() {
	defer close(a.done)
	for e := range a.events {
		batch := []gateway.Event{e}
		full := time.After(time.Second)
	collect:
		for len(batch) < 500 {
			select {
			case e, ok := <-a.events:
				if !ok {
					break collect
				}
				batch = append(batch, e)
			case <-full:
				break collect
			}
		}
		if err := a.write(batch); err != nil {
			slog.Error("调用日志写入数据库失败，已改为输出到进程日志", "count", len(batch), "err", err)
			for _, e := range batch {
				a.log(e)
			}
		}
	}
}

var auditColumns = []string{"at", "user_name", "agent", "via", "server", "tool", "write", "outcome", "detail", "ms", "version", "trace"}

func (a *auditor) write(batch []gateway.Event) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := a.db.CopyFrom(ctx, pgx.Identifier{"calls"}, auditColumns, pgx.CopyFromSlice(len(batch), func(i int) ([]any, error) {
		e := batch[i]
		var version *int
		if e.Version > 0 {
			version = &e.Version
		}
		via := make([]string, len(e.Via))
		for i, a := range e.Via {
			via[i] = clean(a)
		}
		return []any{e.Time, clean(e.User), clean(e.Agent), via, clean(e.Server), clean(e.Tool), e.Write, e.Outcome, clean(e.Detail), e.Duration.Milliseconds(), version, clean(e.Trace)}, nil
	}))
	return err
}

// clean 去掉数据库存不了的字符，也不存太长的。后端的错误信息里什么都可能有。
func clean(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "?"), "\x00", "")
	if r := []rune(s); len(r) > 1000 {
		s = string(r[:1000]) + "..."
	}
	return s
}

func (a *auditor) log(e gateway.Event) {
	a.logged.Add(1)
	slog.Info("调用日志", "at", e.Time, "user", e.User, "agent", e.Agent, "via", e.Via, "server", e.Server, "tool", e.Tool, "write", e.Write, "outcome", e.Outcome, "detail", e.Detail,
		"ms", e.Duration.Milliseconds(), "version", e.Version, "trace", e.Trace)
}

// close 写完剩下的再返回。之后不能再 add。
func (a *auditor) close() {
	close(a.events)
	<-a.done
}
