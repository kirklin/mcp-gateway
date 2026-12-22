package store_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp-gateway/store"
	"mcp-gateway/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

func TestMigrateTogether(t *testing.T) {
	dsn := storetest.NewDSN(t)
	var wg sync.WaitGroup
	for range 4 { // 几个副本同时启动
		wg.Go(func() {
			s, err := store.Open(t.Context(), dsn, store.NewSealer(make([]byte, 32)))
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			if err := s.Migrate(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestSeal(t *testing.T) {
	old, now := make([]byte, 32), make([]byte, 32)
	now[0] = 1
	a := store.NewSealer(old)
	sealed, err := a.Seal(store.ForConnection(1, 2), "令牌")
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := a.Unseal(store.ForConnection(1, 2), sealed, &got); err != nil || got != "令牌" {
		t.Errorf("%q %v", got, err)
	}
	if a.Unseal(store.ForConnection(9, 2), sealed, &got) == nil {
		t.Error("把一个人的令牌挪给别人，应该解不开")
	}
	if store.NewSealer(now).Unseal(store.ForConnection(1, 2), sealed, &got) == nil {
		t.Error("钥匙不对应该解不开")
	}
	if err := store.NewSealer(now, old).Unseal(store.ForConnection(1, 2), sealed, &got); err != nil {
		t.Errorf("换钥匙期间，旧数据要能解开：%v", err)
	}
	for _, bad := range []string{"", "abc", "AAAA,BBBB"} {
		if _, err := store.ParseSecrets(bad); err == nil {
			t.Errorf("%q 应该报错", bad)
		}
	}
}

func TestRekey(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	user, err := store.Value[int64](ctx, s, `insert into users (name) values ('a') returning id`)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := store.Value[int64](ctx, s, `insert into credentials (name, kind, hosts, updated_by) values ('c', 'user', '{h}', 'a') returning id`)
	if err != nil {
		t.Fatal(err)
	}
	put := func(sql, purpose string, args ...any) {
		sealed, err := s.Seal(purpose, "值")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Exec(ctx, sql, append([]any{sealed}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	put(`update credentials set secret = $1 where id = $2`, store.ForCredential(cred), cred)
	put(`insert into connections (token, user_id, credential_id) values ($1, $2, $3)`, store.ForConnection(user, cred), user, cred)
	put(`insert into signing_keys (private, kid) values ($1, $2)`, store.ForSigningKey("k"), "k")

	now := make([]byte, 32)
	now[0] = 1
	s.Sealer = store.NewSealer(now, make([]byte, 32))
	if n, err := s.Rekey(ctx); err != nil || n != 3 {
		t.Fatalf("应该重新加密 3 条：%d %v", n, err)
	}
	only := store.NewSealer(now)
	var got string
	for sql, purpose := range map[string]string{
		`select secret from credentials`:   store.ForCredential(cred),
		`select token from connections`:    store.ForConnection(user, cred),
		`select private from signing_keys`: store.ForSigningKey("k"),
	} {
		raw, err := store.Value[[]byte](ctx, s, sql)
		if err != nil {
			t.Fatal(err)
		}
		if err := only.Unseal(purpose, raw, &got); err != nil || got != "值" {
			t.Errorf("%s：只用新钥匙应该能解开：%q %v", sql, got, err)
		}
	}
}

func TestListen(t *testing.T) {
	s := storetest.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got := make(chan string, 10)
	go s.Listen(ctx, func(kind string) { got <- kind })
	next := func() string {
		select {
		case k := <-got:
			return k
		case <-time.After(5 * time.Second):
			t.Fatal("没有等到通知")
			return ""
		}
	}
	if k := next(); k != "" {
		t.Fatalf("刚连上时应该先通知一次：%q", k)
	}
	if err := store.Notify(ctx, s, store.ReleaseChanged); err != nil {
		t.Fatal(err)
	}
	if k := next(); k != store.ReleaseChanged {
		t.Errorf("得到 %q", k)
	}
	// 断线之后要自己连回来。
	if _, err := s.Exec(ctx, `select pg_terminate_backend(pid) from pg_stat_activity where query like 'listen %'`); err != nil {
		t.Fatal(err)
	}
	select {
	case k := <-got:
		if k != "" {
			t.Errorf("重新连上应该先通知一次：%q", k)
		}
	case <-time.After(10 * time.Second):
		t.Error("断线后没有连回来")
	}
}

func TestClean(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	for _, sql := range []string{
		`insert into once values ('old', now() - interval '1 hour'), ('new', now() + interval '1 hour')`,
		`insert into calls (at, user_name, agent, server, tool, write, outcome, ms) select now() - make_interval(days => d), 'a', '', '', '', false, 'ok', 1 from unnest(array[1, 10, 100]) d`,
		`insert into servers (slug, created_by) values ('a', 'a'), ('b', 'a')`,
		`insert into versions (server_id, number, content, created_by) select s, n, '{}', 'a' from generate_series(1, 2) s, generate_series(1, 105) n`,
		`update servers set live_id = (select id from versions where server_id = 1 and number = 2) where id = 1`,
		`insert into rollouts (at, server, action, actor) select now() - make_interval(days => d), 'a', 'offline', 'a' from unnest(array[100, 99, 98]) d`,
	} {
		if _, err := s.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Clean(ctx, 30); err != nil {
		t.Fatal(err)
	}
	for sql, want := range map[string]int{
		`select count(*) from once`: 1, `select count(*) from calls`: 2,
		`select count(*) from versions where server_id = 1`: 101, // 最近 100 个，加上正在用的那个
		`select count(*) from versions where server_id = 2`: 100,
		`select min(id) from rollouts`:                      3, // 最后一条是整个网关现在的版本号，再旧也要留着
	} {
		if n, err := store.Value[int](ctx, s, sql); err != nil || n != want {
			t.Errorf("%s：得到 %d，应为 %d（%v）", sql, n, want, err)
		}
	}
}

// TestUpgrade 从只有整体发布的旧版本升上来，线上的内容一点不变，历史也都还在。
func TestUpgrade(t *testing.T) {
	ctx := t.Context()
	s, err := store.Open(ctx, storetest.NewDSN(t), store.NewSealer(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, err := os.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	const orders1, orders2, support, gone = `{"slug":"orders","tools":[]}`, `{"slug":"orders","instructions":"新","tools":[]}`, `{"slug":"support","tools":[]}`, `{"slug":"gone","instructions":"旧","tools":[]}`
	for _, sql := range []string{
		string(first),
		`create table schema_versions (name text primary key, applied_at timestamptz not null default now())`,
		`insert into schema_versions (name) values ('migrations/0001_init.sql')`,
		`insert into servers (slug, created_by) values ('orders', 'a'), ('support', 'a'), ('draft', 'a')`, // gone 已经从配置里删掉，但还在线上
		`insert into releases (content, note, created_by) values
			('{"version":"","servers":[` + gone + `,` + orders1 + `]}', '第一版', 'root'),
			('{"version":"","servers":[` + gone + `,` + orders2 + `]}', '', 'root'),
			('{"version":"","servers":[` + gone + `,` + orders2 + `,` + support + `]}', '', 'boss')`,
		`insert into current_release (id, changed_by) values (1, 'boss')`, // 发布到 3，又回滚到 1
		`insert into calls (at, user_name, agent, server, tool, write, outcome, ms, release) values (now(), 'a', '', 'orders', 't', false, 'ok', 1, '3'),
			(now(), 'a', '', 'gone', 't', false, 'ok', 1, '3'), (now(), 'a', '', 'all', 'search_tools', false, 'ok', 1, '3'), (now(), 'a', '', 'orders', 't', false, 'ok', 1, '')`,
		`insert into users (name) values ('@planner'), ('bob')`,
		`insert into clients (id, name, redirect_uris) values ('c1', '@planner', '{}'), ('c2', 'Claude Code', '{}')`,
	} {
		if _, err := s.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // 第二次什么也不该做
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for sql, want := range map[string]string{
		`select string_agg(concat_ws(' ', s.slug, v.number, v.note, v.created_by, v.content->>'instructions'), '，' order by v.id) from versions v join servers s on s.id = v.server_id`: `gone 1 第一版 root 旧，orders 1 第一版 root，orders 2  root 新，support 1  boss`,
		`select string_agg(concat_ws(' ', s.slug, coalesce(v.number, 0), s.live_by), '，' order by s.slug) from servers s left join versions v on v.id = s.live_id`:                      `draft 0，gone 1 boss，orders 1 boss，support 0`,
		`select string_agg(concat_ws(' ', server, action, number, actor), '，' order by id) from rollouts`:                                                                               `gone publish 1 root，orders publish 1 root，orders publish 2 root，support publish 1 boss，orders rollback 1 boss，support offline boss`,
		`select string_agg(server || ' ' || coalesce(version, 0), '，' order by id) from calls`:                                                                                          `orders 2，gone 1，all 0，orders 0`,
		`select string_agg(name, '，' order by id) from users`:                                                                                                                           `user@planner，bob`,
		`select string_agg(name, '，' order by id) from clients`:                                                                                                                         `(@planner)，Claude Code`,
		`select instructions from servers where slug = 'gone'`:                                                                                                                          `旧`,
		`select coalesce(to_regclass('releases')::text, '没有')`:                                                                                                                          `没有`,
	} {
		if got, err := store.Value[string](ctx, s, sql); err != nil || got != want {
			t.Errorf("%s\n得到 %s\n应为 %s（%v）", sql, got, want, err)
		}
	}
}

// TestEncoding 编码不对的库要一开始就说清楚，不要等存中文时才报看不懂的错。
func TestEncoding(t *testing.T) {
	db := storetest.New(t)
	name := "ascii_" + strings.ToLower(rand.Text())
	if _, err := db.Exec(t.Context(), `create database `+name+` encoding 'SQL_ASCII' locale 'C' template template0`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(context.Background(), `drop database `+name+` with (force)`)
	cfg := db.Config().ConnConfig
	other, err := store.Open(t.Context(), fmt.Sprintf("postgres://%s:%s@%s:%d/%s", cfg.User, cfg.Password, cfg.Host, cfg.Port, name), store.NewSealer(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.Migrate(t.Context()); err == nil || !strings.Contains(err.Error(), "SQL_ASCII") {
		t.Errorf("%v", err)
	}
}
