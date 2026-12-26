package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mcp-gateway/control"
	"mcp-gateway/identity"
	"mcp-gateway/internal/demo"
	"mcp-gateway/store"
	"mcp-gateway/store/localpg"
)

// devCommand 在本机跑一整套，只监听 127.0.0.1。
func devCommand(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dev", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "监听的地址，仅支持本机")
	dir := fs.String("dir", ".dev", "数据目录。删除后，将重新开始")
	demoAddr := fs.String("demo", "127.0.0.1:8081", "示例订单服务的地址。设为 off 时，不添加示例")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "在本机试用。首次运行时，会下载 Postgres（约70MB）至 %s。\n已有数据库时，可设置 DATABASE_URL，无需下载。\n", localpg.CacheDir())
		fs.PrintDefaults()
	}
	fs.Parse(args)
	if !localAddr(*addr) || *demoAddr != "off" && !localAddr(*demoAddr) {
		return errors.New("dev 仅供本机试用，地址需为 127.0.0.1。正式部署请使用 serve")
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	home, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	secret, err := keep(filepath.Join(home, "secret"), newSecret)
	if err != nil {
		return err
	}
	password, err := keep(filepath.Join(home, "admin-password"), func() string { return strings.ToLower(rand.Text()[:16]) })
	if err != nil {
		return err
	}

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		if !localpg.Ready() {
			fmt.Printf("正在下载 Postgres（约70MB）至 %s\n", localpg.CacheDir())
		}
		var stop func() error
		if dsn, stop, err = localpg.Start(home, 0, nil); err != nil {
			return err
		}
		defer stop()
	}
	_, port, _ := net.SplitHostPort(*addr)
	env := map[string]string{"DATABASE_URL": dsn, "BASE_URL": "http://localhost:" + port, "GATEWAY_SECRETS": secret, "ADDR": *addr, "OPS_ADDR": "off", "ADMIN_PASSWORD": password, "DRAIN_SECONDS": "0"}
	cfg, err := readConfig(func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return os.Getenv(k)
	})
	if err != nil {
		return err
	}
	a, err := newApp(ctx, cfg)
	if err != nil {
		return err
	}
	if err := a.db.Migrate(ctx); err != nil {
		return err
	}
	if err := a.firstAdmin(ctx); err != nil {
		return err
	}
	if *demoAddr != "off" {
		l, err := net.Listen("tcp", *demoAddr)
		if err != nil {
			return fmt.Errorf("启动示例服务失败，可使用 -demo 更换地址：%w", err)
		}
		go http.Serve(l, demo.New())
		if err := a.seed(ctx, "http://"+*demoAddr); err != nil {
			return err
		}
	}
	if same, err := a.identity.HasPassword(ctx, "admin", password); err != nil {
		return err
	} else if !same {
		password = "已修改，请使用修改后的密码。忘记密码时，可删除数据目录重新开始"
	}
	fmt.Printf("\n控制台    %s\n用户名    admin\n密码      %s\n数据目录  %s\n", cfg.BaseURL, password, home)
	if *demoAddr != "off" {
		fmt.Printf("\n在 Claude Code 中使用：\n  claude mcp add --transport http orders %s/orders/mcp\n添加后，在 Claude Code 中输入 /mcp，选择 orders 并登录。\n", cfg.BaseURL)
	}
	fmt.Println("\n按 Ctrl-C 停止。")
	return a.run(ctx)
}

// keep 第一次运行时生成一个值存进文件，以后一直用它。
func keep(file string, generate func() string) (string, error) {
	raw, err := os.ReadFile(file)
	if err == nil {
		return strings.TrimSpace(string(raw)), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	v := generate()
	return v, os.WriteFile(file, []byte(v+"\n"), 0o600)
}

// seed 把示例服务接进来，走的就是人在界面上点的那几步。已经有服务的话什么也不做。
func (a *app) seed(ctx context.Context, demoURL string) error {
	if some, err := store.Value[bool](ctx, a.db, `select exists (select 1 from sources)`); err != nil || some {
		return err
	}
	me := &identity.User{Name: "admin", Roles: []string{identity.Admin}}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := a.control.SaveSource(ctx, me, control.SourceInput{Name: "示例订单服务", Protocol: "http", URL: demoURL + "/openapi.yaml", Options: map[string]string{"baseURL": demoURL}, EveryMinutes: 60}); err != nil {
		return err
	}
	pending, err := a.control.Pending(ctx)
	if err != nil {
		return err
	}
	server, err := a.control.SaveServer(ctx, me, control.Server{Slug: "orders", Title: "示例：查询订单和退款", Instructions: "金额单位为分。退款前，请先用 getOrder 核对订单。"})
	if err != nil {
		return err
	}
	var tools []control.ServerTool
	for _, d := range pending {
		if err := a.control.Review(ctx, me, control.Decision{Revision: d.Next.ID, Edits: d.Next.Edits, Approve: true}); err != nil {
			return err
		}
		tools = append(tools, control.Defaults(d.Tool))
	}
	if err := a.control.SetTools(ctx, me, server, tools); err != nil {
		return err
	}
	if _, err := a.identity.AddPolicy(ctx, me.Name, identity.Policy{Subject: "*", Server: "orders", Access: "all", Effect: "allow", Note: "示例，所有用户登录后均可使用"}); err != nil {
		return err
	}
	plan, err := a.control.Plan(ctx, me, server)
	if err != nil {
		return err
	}
	_, err = a.control.Publish(ctx, me, server, plan.Hash, "示例")
	return err
}
