package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/protocol/egress"
	"mcp-gateway/store"
)

// previewCommand 预览一个接口定义，列出能变成哪些工具。
func previewCommand(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("preview", flag.ExitOnError)
	src, services := gateway.Source{Options: map[string]string{}}, egress.NewNetwork(egress.DNS{}, nil)
	var kinds []string
	for _, r := range registry(services) {
		kinds = append(kinds, fmt.Sprintf("\n%-9s %s", r.ID, r.Title))
	}
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "预览接口定义可生成的工具，不保存内容，无需数据库。例如 gateway preview http://orders.internal:8080/openapi.json")
		fs.PrintDefaults()
	}
	fs.StringVar(&src.Protocol, "protocol", "http", "协议类型："+strings.Join(kinds, ""))
	fs.StringVar(&src.URL, "url", "", "接口定义的地址。gRPC 服务填写 主机:端口")
	file := fs.String("file", "", "本地的接口定义文件。设置后，不再从地址读取")
	fs.Func("option", "协议类型的选项，格式为 名称=值，可多次使用。例如 baseURL=https://api.example.com 或 tls=true", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			return errors.New("格式需为 名称=值")
		}
		src.Options[k] = v
		return nil
	})
	fs.Parse(args)
	if *file != "" {
		var err error
		if src.Document, err = os.ReadFile(*file); err != nil {
			return fmt.Errorf("无法读取文件 %s，请检查路径和权限", *file)
		}
	}
	if src.URL == "" {
		src.URL = fs.Arg(0)
	}
	if src.URL == "" && *file == "" {
		return errors.New("请填写接口定义的地址，或使用 -file 指定本地文件。加 -h 可查看参数")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	c, err := gateway.Import(ctx, protocols(services), src)
	if need := (*gateway.NeedsOption)(nil); errors.As(err, &need) {
		if len(need.Suggest) == 0 {
			return fmt.Errorf("接口定义中未声明接口地址，请使用 -option %s=地址 指定", need.Name)
		}
		return fmt.Errorf("接口定义中声明的地址为 %s，确认后请使用 -option %s=%s 指定", strings.Join(need.Suggest, "、"), need.Name, need.Suggest[0])
	} else if err != nil {
		return errors.New("获取接口定义失败：" + gateway.Reason(err))
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, t := range c.Tools {
		kind := "只读"
		if t.Write {
			kind = "写操作"
		}
		desc, _, _ := strings.Cut(t.Description, "\n")
		if r := []rune(desc); len(r) > 60 {
			desc = string(r[:60]) + "..."
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", t.Name, kind, desc)
	}
	w.Flush()
	for _, s := range c.Skipped {
		fmt.Println("未导入：" + s)
	}
	for _, s := range c.Auth {
		fmt.Println("认证方式：" + s)
	}
	fmt.Printf("可生成%d个工具\n", len(c.Tools))
	return nil
}

func keygenCommand(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "生成主密钥，用于设置 GATEWAY_SECRETS。请妥善备份，丢失后，数据库中的凭证将无法恢复。")
	}
	fs.Parse(args)
	fmt.Println(newSecret())
	return nil
}

func newSecret() string {
	key := make([]byte, 32)
	rand.Read(key)
	return base64.StdEncoding.EncodeToString(key)
}

// openStore 给运维命令用，只需要数据库和主密钥。
func openStore(ctx context.Context) (*store.Store, error) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return nil, errors.New("未设置 DATABASE_URL")
	}
	secrets, err := store.ParseSecrets(os.Getenv("GATEWAY_SECRETS"))
	if err != nil {
		return nil, fmt.Errorf("GATEWAY_SECRETS：%w", err)
	}
	db, err := store.Open(ctx, dsn, store.NewSealer(secrets...))
	if err != nil {
		return nil, err
	}
	return db, db.Migrate(ctx)
}

// userCommand 新建本地账号。已经有的就重置密码。
func userCommand(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("user", flag.ExitOnError)
	name := fs.String("name", "", "用户名")
	roles := fs.String("roles", "", "角色，多个用逗号分隔，admin 为管理员。不填写时，已有用户的角色保持不变")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "添加本地账号，或重置已有账号的密码。密码通过 USER_PASSWORD 设置，未设置时随机生成。\n需先设置 DATABASE_URL 和 GATEWAY_SECRETS。")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	if *name == "" {
		fs.Usage()
		return errors.New("请使用 -name 填写用户名")
	}
	db, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	password := os.Getenv("USER_PASSWORD")
	if password == "" {
		password = rand.Text()
	}
	list := strings.FieldsFunc(*roles, func(r rune) bool { return r == ',' || r == ' ' })
	if err := setUser(ctx, db, *name, password, list); err != nil {
		return err
	}
	if os.Getenv("USER_PASSWORD") == "" {
		fmt.Printf("用户名 %s\n密码   %s\n", *name, password)
	} else {
		fmt.Printf("已设置%q的密码\n", *name)
	}
	return nil
}

const byCommand = "命令行"

func setUser(ctx context.Context, db *store.Store, name, password string, roles []string) error {
	ids := identity.New(db, identity.Config{})
	id, err := store.Value[int64](ctx, db, `select id from users where name = $1`, strings.ToLower(strings.TrimSpace(name)))
	if errors.Is(err, store.ErrNone) {
		_, err = ids.CreateLocal(ctx, byCommand, name, password, roles)
		return err
	} else if err != nil {
		return err
	}
	if err := ids.SetPassword(ctx, byCommand, id, password); err != nil || len(roles) == 0 {
		return err
	}
	return ids.Update(ctx, &identity.User{Name: byCommand, Roles: []string{identity.Admin}}, id, roles, false)
}

func rekeyCommand(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("rekey", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `使用第一个主密钥，重新加密数据库中的密钥和令牌。轮换主密钥的步骤：
  1. 将新密钥写在 GATEWAY_SECRETS 的最前面，保留旧密钥，然后重启全部副本
  2. 运行 gateway rekey
  3. 从 GATEWAY_SECRETS 中移除旧密钥，再次重启全部副本`)
	}
	fs.Parse(args)
	db, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	n, err := db.Rekey(ctx)
	if err != nil {
		return err
	}
	if err := db.Tx(ctx, func(tx pgx.Tx) error {
		return store.Record(ctx, tx, byCommand, "轮换主密钥", "", map[string]int{"values": n})
	}); err != nil {
		return err
	}
	fmt.Printf("已重新加密%d项，可以移除旧密钥\n", n)
	return nil
}
