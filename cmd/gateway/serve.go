package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mcp-gateway/confirm"
	"mcp-gateway/control"
	"mcp-gateway/credential"
	"mcp-gateway/discovery"
	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/protocol/egress"
	"mcp-gateway/store"
	"mcp-gateway/web"
)

func serveCommand(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	role := fs.String("role", "all", "运行角色：all 为全部，data 为数据面，仅处理工具调用，control 为控制面，仅处理登录、控制台和定时任务")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "启动网关。")
		fs.PrintDefaults()
		fmt.Fprintln(fs.Output(), "\n"+settings)
	}
	fs.Parse(args)
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	cfg, err := readConfig(os.Getenv)
	if err != nil {
		return fmt.Errorf("配置错误，加 -h 可查看说明：\n%w", err)
	}
	if cfg.Role = *role; cfg.Role != "all" && cfg.Role != "data" && cfg.Role != "control" {
		return errors.New("-role 需为 all、data 或 control")
	}
	a, err := newApp(ctx, cfg)
	if err != nil {
		return err
	}
	return a.run(ctx)
}

// app 是拼好的网关。
type app struct {
	config
	db       *store.Store
	gateway  *gateway.Gateway
	services *egress.Network // 工具调用的服务
	identity *identity.Service
	creds    *credential.Service
	control  *control.Service
	handler  http.Handler
	audit    *auditor
	metrics  *metrics
	ready    atomic.Bool // 有内容可用了
	leaving  atomic.Bool // 正在退出

	mu   sync.Mutex // 同一时间只有一个在更新
	seen snapshot   // 现在用着的内容
}

func newApp(ctx context.Context, cfg config) (*app, error) {
	db, err := store.Open(ctx, cfg.DatabaseURL, store.NewSealer(cfg.Secrets...))
	if err != nil {
		return nil, err
	}
	public, internal := egress.Public(), egress.Internal()
	if cfg.OIDC != nil {
		cfg.OIDC.HTTP = internal
	}
	a := &app{config: cfg, db: db, services: egress.NewNetwork(egress.DNS{}, cfg.Mesh), audit: newAuditor(db), metrics: newMetrics()}
	a.creds = credential.New(db, cfg.BaseURL, public, internal)
	a.identity = identity.New(db, identity.Config{BaseURL: cfg.BaseURL, OIDC: cfg.OIDC, SignUp: cfg.SignUp, HTTP: public, Internal: internal, Keys: a.creds, Known: func(slug string) bool { return a.gateway.Has(slug) }})
	pages := confirm.New(db, cfg.BaseURL)
	all := protocols(a.services)
	a.gateway, err = gateway.New(gateway.Config{
		BaseURL:     cfg.BaseURL,
		AuthServers: []string{cfg.BaseURL},
		Secret:      store.Derive(cfg.Secrets[0], "gateway state"),
		Protocols:   all,
		Verify:      a.identity.Verify,
		Allow:       a.identity.Allow,
		Credentials: a.creds.Credentials,
		Rejected:    a.creds.Rejected,
		Once:        pages.Once,
		Approve:     pages.Approve,
		Audit: func(e gateway.Event) {
			a.metrics.call(e)
			a.audit.add(e)
		},
	})
	if err != nil {
		return nil, err
	}
	places := map[string]discovery.Finder{}
	var kinds []web.FinderInfo
	for _, f := range finders(a.services) {
		if kinds = append(kinds, f.FinderInfo); f.Finder != nil {
			places[f.ID] = f.Finder
		}
	}
	a.control = control.New(db, a.creds, control.Config{Protocols: all, Finders: places, Check: a.gateway.Check, TwoPerson: cfg.TwoPerson})

	var infos []web.ProtocolInfo
	for _, r := range registry(a.services) {
		infos = append(infos, r.ProtocolInfo)
	}
	console, err := web.New(web.Config{BaseURL: cfg.BaseURL, DB: db, Identity: a.identity, Credentials: a.creds, Confirm: pages, Control: a.control, Gateway: a.gateway, Protocols: infos, Finders: kinds, IPHeader: cfg.IPHeader})
	if err != nil {
		return nil, err
	}
	a.handler = route(cfg.Role, a.gateway.Handler(), console)
	return a, nil
}

// route 把 agent 的请求交给数据面，其他的交给管理端。两边可以分开部署，前面按路径转发就行。
func route(role string, data, console http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forAgent := strings.HasSuffix(r.URL.Path, "/mcp") && !strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource/")
		switch {
		case forAgent && role != "control":
			data.ServeHTTP(w, r)
		case !forAgent && role != "data":
			console.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

// run 一直跑到 ctx 结束，然后处理完手上的请求再退出。
func (a *app) run(ctx context.Context) error {
	var servers []*http.Server
	failed := make(chan error, 2)
	serve := func(addr string, h http.Handler) error {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		s := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn)}
		servers = append(servers, s)
		go func() { failed <- s.Serve(l) }()
		return nil
	}
	err := serve(a.Addr, a.handler)
	if err == nil && a.OpsAddr != "" {
		err = serve(a.OpsAddr, a.ops())
	}
	if err != nil {
		return err
	}
	jobs, stop := context.WithCancel(ctx)
	defer stop()
	var background sync.WaitGroup
	background.Go(func() { a.follow(jobs) })
	slog.Info("已启动", "addr", a.Addr, "url", a.BaseURL, "role", a.Role)

	select {
	case err = <-failed:
	case <-ctx.Done():
		slog.Info("正在退出，处理中的请求完成后停止")
		a.leaving.Store(true)
		time.Sleep(a.Drain)
	}
	stop()
	limited, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, s := range servers {
		s.Shutdown(limited)
	}
	background.Wait()
	a.audit.close()
	a.db.Close()
	return err
}

// follow 准备好数据库，然后一直跟着它更新，并跑定时任务。
func (a *app) follow(ctx context.Context) {
	for first := true; ; first = false {
		err := a.db.Migrate(ctx)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return
		}
		if first && a.Snapshot != "" {
			if err := a.restore(); err != nil {
				slog.Warn("读取线上版本快照失败", "file", a.Snapshot, "err", err)
			} else {
				slog.Warn("无法连接数据库，使用线上版本快照", "version", a.gateway.Version(), "savedAt", a.seen.SavedAt)
			}
		}
		slog.Error("数据库未就绪，5秒后将自动重试", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
	var jobs sync.WaitGroup
	defer jobs.Wait()
	if a.Role != "data" {
		if err := a.firstAdmin(ctx); err != nil && ctx.Err() == nil {
			slog.Error("创建管理员失败", "err", err)
		}
		jobs.Go(func() { a.control.Run(ctx) })
		jobs.Go(func() {
			every(ctx, time.Hour, func() error { return a.db.Clean(ctx, a.AuditDays) }, "清理过期数据失败")
		})
	}
	// 平时靠数据库通知，马上就能更新。再每分钟核对一次，以防通知丢了，例如中间隔着连接池。
	jobs.Go(func() {
		every(ctx, time.Minute, func() error { return a.refresh(ctx, "") }, "检查更新失败，继续使用当前配置")
	})
	a.db.Listen(ctx, func(kind string) {
		if err := a.refresh(ctx, kind); err != nil && ctx.Err() == nil {
			slog.Error("更新失败，继续使用当前配置", "kind", kind, "err", err)
		}
	})
}

func every(ctx context.Context, d time.Duration, f func() error, failure string) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(d):
			if err := f(); err != nil && ctx.Err() == nil {
				slog.Error(failure, "err", err)
			}
		}
	}
}

// refresh 换上数据库里最新的内容。kind 说明变的是哪一类，空表示全都核对一遍。
func (a *app) refresh(ctx context.Context, kind string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if kind == store.AuthChanged {
		// 只在真的有变化时清空。平时不清：令牌本来就每 30 秒重查一次，
		// 而数据库断开时，要靠这些记录让正在用的 agent 继续用。
		a.identity.Forget()
		return nil
	}
	next := a.seen
	if kind == "" || kind == store.ReleaseChanged {
		var err error
		if next.Release, err = a.control.Live(ctx, a.seen.Release); err != nil {
			return err
		}
	}
	if kind == "" || kind == store.ConfigChanged {
		var err error
		if next.Policies, err = a.identity.Policies(ctx); err != nil {
			return err
		}
		if next.Credentials, err = a.creds.Load(ctx); err != nil {
			return err
		}
	}
	return a.use(next, true)
}

// firstAdmin 在还没有任何用户时建一个管理员。
func (a *app) firstAdmin(ctx context.Context) error {
	some, err := store.Value[bool](ctx, a.db, `select exists (select 1 from users)`)
	if err != nil || some {
		return err
	}
	if a.AdminPassword == "" {
		if a.OIDC == nil {
			slog.Warn("暂无用户，无法登录。请运行 gateway user -name admin -roles admin")
		}
		return nil
	}
	_, err = a.identity.CreateLocal(ctx, "系统", "admin", a.AdminPassword, []string{identity.Admin})
	if p := (*store.Problem)(nil); errors.As(err, &p) && p.Status == http.StatusConflict {
		return nil // 另一个副本刚建好
	}
	if err == nil {
		slog.Info("已添加管理员 admin，密码与 ADMIN_PASSWORD 相同，请在登录后修改")
	}
	return err
}
