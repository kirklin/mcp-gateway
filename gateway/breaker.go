package gateway

import (
	"sync"
	"time"
)

// breaker 在一个工具连续故障后暂停调用它，免得请求都堵在一个坏掉的后端上。
// 过一段时间放一个请求去试，成功就恢复。
type breaker struct {
	after int
	wait  time.Duration

	mu sync.Mutex
	m  map[string]*circuit
}

type circuit struct {
	fails   int
	until   time.Time // 在这之前不放行
	probing bool      // 已经放了一个去试，还没回来
}

// open 报告现在是不是暂停着。只看不占名额，用来在打扰用户之前先挡掉。
func (b *breaker) open(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.m[key]
	return c != nil && c.fails >= b.after && (c.probing || time.Now().Before(c.until))
}

// enter 报告能不能调用。返回真之后必须调用一次 leave。
func (b *breaker) enter(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.m[key]
	if c == nil || c.fails < b.after {
		return true
	}
	if c.probing || time.Now().Before(c.until) {
		return false
	}
	c.probing = true
	return true
}

// health 是一次调用看出来的后端状况。
type health int

const (
	unknown health = iota // 看不出来，例如客户端中途取消了
	healthy
	faulty
)

func (b *breaker) leave(key string, h health) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.m[key]
	switch {
	case h == healthy:
		delete(b.m, key)
	case h == unknown && c != nil:
		c.probing = false
	case h == faulty:
		if c == nil {
			if b.m == nil {
				b.m = map[string]*circuit{}
			}
			c = &circuit{}
			b.m[key] = c
		}
		c.fails++
		c.probing = false
		c.until = time.Now().Add(b.wait)
	}
}

// paused 列出正暂停着的工具，给监控用。
func (b *breaker) paused() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []string{}
	for k, c := range b.m {
		if c.fails >= b.after {
			out = append(out, k)
		}
	}
	return out
}
