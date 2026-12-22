package limit

import (
	"testing"
	"time"
)

func TestKeyed(t *testing.T) {
	var l Keyed
	for range 600 {
		l.Take("a", 600)
	}
	wait := l.Take("a", 600)
	if wait <= 0 || wait > 200*time.Millisecond {
		t.Fatalf("每分钟 600 次，用完后大约等 0.1 秒：%v", wait)
	}
	time.Sleep(wait + 10*time.Millisecond)
	if l.Take("a", 600) > 0 {
		t.Error("等够了就该放行；被拒的那次不该占额度")
	}
	l.Take("b", 5)
	l.swept, l.buckets["b"].used = time.Time{}, time.Time{}
	l.Take("a", 600)
	if l.buckets["b"] != nil {
		t.Error("闲置的额度没有清掉")
	}
}
