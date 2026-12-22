// Package storetest 给测试准备真的 Postgres，每个测试一个空库。
package storetest

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/store"
	"mcp-gateway/store/localpg"
)

// Main 跑一个包的测试，结束后关掉为它启动的 Postgres。
func Main(m *testing.M) {
	code := m.Run()
	if stop != nil {
		stop()
	}
	os.Exit(code)
}

var (
	once sync.Once
	stop func()
	base string // 能建库的连接地址
	why  string // 用不了的原因
)

// New 返回一个建好表的空库。
//
// 设置了 TEST_DATABASE_URL 就用它；否则用 gateway dev 下载过的 Postgres 临时启动一个。两样都没有就跳过。
func New(t testing.TB) *store.Store {
	t.Helper()
	dsn := NewDSN(t)
	s, err := store.Open(t.Context(), dsn, store.NewSealer(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

// NewDSN 建一个空库，返回它的地址，不建表。
func NewDSN(t testing.TB) string {
	t.Helper()
	once.Do(start)
	if base == "" {
		t.Skip(why)
	}
	name := "test_" + strings.ToLower(rand.Text())
	admin(t, "create database "+name)
	t.Cleanup(func() { admin(t, "drop database "+name+" with (force)") })
	cfg, err := pgx.ParseConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", cfg.User, cfg.Password, cfg.Host, cfg.Port, name)
}

func admin(t testing.TB, sql string) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

func start() {
	if base = os.Getenv("TEST_DATABASE_URL"); base != "" {
		return
	}
	if !localpg.Ready() {
		why = "未找到 Postgres，请设置 TEST_DATABASE_URL，或先运行 gateway dev 下载"
		return
	}
	dir, err := os.MkdirTemp("", "mcp-gateway-pg-")
	if err != nil {
		why = err.Error()
		return
	}
	dsn, stopPG, err := localpg.Start(dir, 0, map[string]string{"fsync": "off", "max_connections": "200"})
	if err != nil {
		os.RemoveAll(dir)
		why = err.Error()
		return
	}
	base = dsn
	stop = func() { stopPG(); os.RemoveAll(dir) }
}
