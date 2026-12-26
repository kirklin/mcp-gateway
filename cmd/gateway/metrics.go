package main

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"mcp-gateway/gateway"
	"mcp-gateway/protocol/egress"
)

// metrics 按 Prometheus 的文本格式输出监控数据。只有几个计数，自己写比引一个库简单。
type metrics struct {
	mu      sync.Mutex
	calls   map[[3]string]int64   // server、工具、结果 → 次数
	seconds map[string]*histogram // server → 耗时分布
}

type histogram struct {
	buckets [10]int64
	sum     float64
	count   int64
}

var bounds = [10]float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 10, 30}

func newMetrics() *metrics {
	return &metrics{calls: map[[3]string]int64{}, seconds: map[string]*histogram{}}
}

func (m *metrics) call(e gateway.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls[[3]string{e.Server, e.Tool, e.Outcome}]++
	h := m.seconds[e.Server]
	if h == nil {
		h = &histogram{}
		m.seconds[e.Server] = h
	}
	s := e.Duration.Seconds()
	h.sum += s
	h.count++
	for i, b := range bounds {
		if s <= b {
			h.buckets[i]++
		}
	}
}

func (m *metrics) write(w io.Writer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fmt.Fprint(w, "# HELP mcp_calls_total 工具调用次数。outcome 为 failed 或 broken 时需告警。\n# TYPE mcp_calls_total counter\n")
	for _, k := range slices.SortedFunc(maps.Keys(m.calls), func(a, b [3]string) int { return slices.Compare(a[:], b[:]) }) {
		fmt.Fprintf(w, "mcp_calls_total{server=%s,tool=%s,outcome=%s} %d\n", label(k[0]), label(k[1]), label(k[2]), m.calls[k])
	}
	fmt.Fprint(w, "# HELP mcp_call_seconds 工具调用耗时，包含上游服务的响应时间。\n# TYPE mcp_call_seconds histogram\n")
	for _, server := range slices.Sorted(maps.Keys(m.seconds)) {
		h := m.seconds[server]
		for i, b := range bounds {
			fmt.Fprintf(w, "mcp_call_seconds_bucket{server=%s,le=\"%g\"} %d\n", label(server), b, h.buckets[i])
		}
		fmt.Fprintf(w, "mcp_call_seconds_bucket{server=%s,le=\"+Inf\"} %d\nmcp_call_seconds_sum{server=%s} %g\nmcp_call_seconds_count{server=%s} %d\n",
			label(server), h.count, label(server), h.sum, label(server), h.count)
	}
}

func writeBackends(w io.Writer, all []egress.Backend) {
	fmt.Fprint(w, "# HELP mcp_backend_addresses 多地址上游服务中各状态的地址数。state 为 out 表示连续失败，已临时摘除。\n# TYPE mcp_backend_addresses gauge\n")
	for _, b := range all {
		fmt.Fprintf(w, "mcp_backend_addresses{host=%s,state=\"ok\"} %d\nmcp_backend_addresses{host=%s,state=\"out\"} %d\n", label(b.Host), b.OK, label(b.Host), b.Out)
	}
}

func label(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}

// ops 是给运维用的端口：监控数据和健康检查。不要对外开放。
func (a *app) ops() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !a.ready.Load() || a.leaving.Load() {
			http.Error(w, "未就绪或正在退出", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		a.metrics.write(w)
		gauge := func(name, help string, v any) {
			fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %v\n", name, help, name, name, v)
		}
		a.mu.Lock()
		saved := a.seen.SavedAt
		a.mu.Unlock()
		fmt.Fprintf(w, "# HELP mcp_release_info 正在使用的版本。\n# TYPE mcp_release_info gauge\nmcp_release_info{version=%s} 1\n", label(a.gateway.Version()))
		gauge("mcp_config_changed_seconds", "上次更新配置的时间。", saved.Unix())
		gauge("mcp_paused_tools", "因上游服务连续失败而熔断的工具数。", len(a.gateway.Paused()))
		writeBackends(w, a.services.Backends())
		gauge("mcp_audit_waiting", "待写入数据库的调用日志数。", len(a.audit.events))
		fmt.Fprintf(w, "# HELP mcp_audit_logged_total 写入数据库失败，已改为输出到进程日志的调用日志数。\n# TYPE mcp_audit_logged_total counter\nmcp_audit_logged_total %d\n", a.audit.logged.Load())
		db := a.db.Stat()
		gauge("mcp_db_connections", "数据库连接数。", db.TotalConns())
		gauge("mcp_db_connections_busy", "使用中的数据库连接数。", db.AcquiredConns())
		gauge("mcp_db_connections_max", "数据库连接数上限。", db.MaxConns())
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		gauge("go_goroutines", "协程数。", runtime.NumGoroutine())
		gauge("go_memstats_heap_inuse_bytes", "使用中的堆内存。", mem.HeapInuse)
		gauge("process_start_time_seconds", "进程启动时间。", started.Unix())
	})
	return mux
}

var started = time.Now()
