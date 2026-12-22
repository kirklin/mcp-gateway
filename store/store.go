// Package store 管数据库连接、建表、变更通知和加密。
package store

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Store 是数据库连接池，加上加解密。
type Store struct {
	*pgxpool.Pool
	*Sealer
}

// Open 准备连接池。这一步不会真的去连，所以数据库暂时连不上也能启动。
func Open(ctx context.Context, dsn string, sealer *Sealer) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("数据库地址无效：%w", err)
	}
	if cfg.ConnConfig.RuntimeParams["application_name"] == "" {
		cfg.ConnConfig.RuntimeParams["application_name"] = "mcp-gateway"
	}
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	}
	if !strings.Contains(dsn, "pool_max_conns") {
		cfg.MaxConns = 20 // 默认只有核数那么多。刷新第三方令牌时要占着连接等对方回答，太少会互相卡住
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Store{Pool: pool, Sealer: sealer}, nil
}

// Migrate 建表和升级表结构。几个副本同时启动也没关系，只有一个会真的去做。
func (s *Store) Migrate(ctx context.Context) error {
	return s.Tx(ctx, func(tx pgx.Tx) error {
		encoding, err := Value[string](ctx, tx, `select current_setting('server_encoding')`)
		if err != nil {
			return err
		}
		if encoding != "UTF8" {
			return fmt.Errorf("数据库的编码为 %s，无法保存中文。请使用 create database ... encoding 'UTF8' template template0 重新创建数据库", encoding)
		}
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(7203451)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `create table if not exists schema_versions (name text primary key, applied_at timestamptz not null default now())`); err != nil {
			return err
		}
		files, err := fs.Glob(migrations, "migrations/*.sql")
		if err != nil {
			return err
		}
		for _, f := range files { // 按文件名排好了序
			tag, err := tx.Exec(ctx, `insert into schema_versions (name) values ($1) on conflict do nothing`, f)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			sql, err := migrations.ReadFile(f)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("%s：%w", f, err)
			}
			slog.Info("已更新数据库结构", "file", f)
		}
		return nil
	})
}

// Tx 在一个事务里执行 f，f 报错就全部撤销。
func (s *Store) Tx(ctx context.Context, f func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.Pool, f)
}

// DB 是连接池或事务。
type DB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// All 查出全部行，按列名填进 T。没有结果时返回空切片，不是 nil。
func All[T any](ctx context.Context, db DB, sql string, args ...any) ([]T, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByName[T])
	if out == nil {
		out = []T{}
	}
	return out, err
}

// One 查一行，按列名填进 T。没有的话返回 ErrNone。
func One[T any](ctx context.Context, db DB, sql string, args ...any) (T, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return *new(T), err
	}
	return pgx.CollectOneRow(rows, pgx.RowToStructByName[T])
}

// Value 查一个值。
func Value[T any](ctx context.Context, db DB, sql string, args ...any) (T, error) {
	var v T
	err := db.QueryRow(ctx, sql, args...).Scan(&v)
	return v, err
}

// ErrNone 表示没有查到。
var ErrNone = pgx.ErrNoRows

// Problem 是要告诉用户的错误。Status 是 HTTP 状态码。其他错误一律当内部错误，只进日志。
type Problem struct {
	Status int
	Text   string
	Data   any // 界面要用的附加信息，例如还缺哪个选项
}

func (p *Problem) Error() string { return p.Text }

func Problemf(status int, format string, args ...any) error {
	return &Problem{Status: status, Text: fmt.Sprintf(format, args...)}
}

// Explain 把违反约束的数据库错误换成人看得懂的说明。
func Explain(err error, unique, foreign string) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23505":
			return Problemf(409, "%s", unique)
		case "23503":
			return Problemf(409, "%s", foreign)
		}
	}
	return err
}

// Record 记下谁改了什么。和改动放在同一个事务里，改成了就一定有记录。
func Record(ctx context.Context, db DB, actor, action, target string, detail any) error {
	var raw json.RawMessage
	if detail != nil {
		var err error
		if raw, err = json.Marshal(detail); err != nil {
			return err
		}
	}
	_, err := db.Exec(ctx, `insert into changes (actor, action, target, detail) values ($1, $2, $3, $4)`, actor, action, target, raw)
	return err
}

// 通知的种类。
const (
	ReleaseChanged = "release" // 有 MCP Server 换了版本
	ConfigChanged  = "config"  // 策略、凭证或签名密钥变了
	AuthChanged    = "auth"    // 令牌或用户变了，缓存要作废
)

const channel = "mcp_gateway"

// Notify 告诉所有副本有东西变了。放在事务里的话，提交之后才会发出去。
func Notify(ctx context.Context, db DB, kind string) error {
	_, err := db.Exec(ctx, `select pg_notify($1, $2)`, channel, kind)
	return err
}

// Listen 一直等通知，直到 ctx 结束。每次（重新）连上都会先用空的 kind 调一次 f，
// 因为断开期间可能漏掉了通知。
func (s *Store) Listen(ctx context.Context, f func(kind string)) {
	for ctx.Err() == nil {
		err := s.listen(ctx, f)
		if ctx.Err() != nil {
			return
		}
		slog.Warn("无法接收数据库的更新通知，5秒后将重新连接", "err", err)
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *Store) listen(ctx context.Context, f func(string)) error {
	conn, err := pgx.ConnectConfig(ctx, s.Config().ConnConfig) // 单独一个连接，不占用连接池
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "listen "+channel); err != nil {
		return err
	}
	f("")
	for {
		// 定时醒一次，顺便确认连接还活着。对方机器突然断电时，光等是等不到错误的。
		wait, cancel := context.WithTimeout(ctx, 30*time.Second)
		n, err := conn.WaitForNotification(wait)
		cancel()
		switch {
		case err == nil:
			f(n.Payload)
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, context.DeadlineExceeded):
			ping, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Ping(ping)
			cancel()
			if err != nil {
				return err
			}
		default:
			return err
		}
	}
}

// Clean 删掉过期的临时数据，以及超过 days 天的调用日志。days 为 0 表示一直保留。
func (s *Store) Clean(ctx context.Context, days int) error {
	for _, sql := range []string{
		`delete from sessions where expires_at < now()`,
		`delete from tokens where expires_at < now() - interval '7 days'`, // 留几天，界面上能看到是过期了
		`delete from once where expires_at < now()`,
		`delete from confirmations where expires_at < now()`,
		`delete from clients c where created_at < now() - interval '1 day' and not exists (select 1 from tokens t where t.client_id = c.id)`,
		`delete from versions v using (select id, row_number() over (partition by server_id order by number desc) as age from versions) a
			where a.id = v.id and a.age > 100 and not exists (select 1 from servers s where s.live_id = v.id)`,
	} {
		if _, err := s.Exec(ctx, sql); err != nil {
			return err
		}
	}
	if days <= 0 {
		return nil
	}
	if _, err := s.Exec(ctx, `delete from rollouts where at < now() - make_interval(days => $1) and id < (select max(id) from rollouts)`, days); err != nil { // 最后一条是整个网关现在的版本号，要留着
		return err
	}
	for { // 一次删一批，免得长时间占着表
		tag, err := s.Exec(ctx, `delete from calls where id in (select id from calls where at < now() - make_interval(days => $1) limit 5000)`, days)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
	}
}
