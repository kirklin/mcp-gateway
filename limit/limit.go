// Package limit 是令牌桶限流。
package limit

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Keyed 给每个键单独限流。只在本进程里计数，所以有几个副本，总上限就是几倍。
type Keyed struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	*rate.Limiter
	used time.Time
}

// Take 用掉一次额度。额度用完时返回要等多久。平均速度是每分钟 perMin 次，允许短时间内连着用。
func (l *Keyed) Take(key string, perMin int) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(l.swept) > time.Minute { // 闲置的额度早就回满了，删掉也不影响
		for k, b := range l.buckets {
			if now.Sub(b.used) > 2*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b := l.buckets[key]
	if b == nil || b.Burst() != perMin {
		if l.buckets == nil {
			l.buckets = map[string]*bucket{}
		}
		b = &bucket{Limiter: rate.NewLimiter(rate.Limit(perMin)/60, perMin)}
		l.buckets[key] = b
	}
	b.used = now
	r := b.ReserveN(now, 1)
	wait := r.DelayFrom(now)
	if wait > 0 {
		r.CancelAt(now)
	}
	return wait
}
