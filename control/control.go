// Package control 是控制面：从接口定义读出工具，经人审核，编成 MCP Server，再发布给数据面。
//
// 接口定义变了，不会直接影响线上。变化先变成一个待审核的版本，审核通过并发布之后才生效，
// 在那之前线上一直用原来通过审核的版本。
package control

import (
	"cmp"
	"context"
	"strings"

	"mcp-gateway/credential"
	"mcp-gateway/discovery"
	"mcp-gateway/gateway"
	"mcp-gateway/identity"
	"mcp-gateway/store"
)

// Config 是控制面的配置。
type Config struct {
	Protocols map[string]gateway.Protocol
	Finders   map[string]discovery.Finder // 能去哪些地方找服务
	Check     func(gateway.Server) error  // 发布前试编译
	TwoPerson bool                        // 自己导入或改过的工具，要由另一个人审核
}

// Service 是控制面。
type Service struct {
	Config
	db    *store.Store
	creds *credential.Service
	wake  chan struct{} // 让定时任务马上跑一轮
}

func New(db *store.Store, creds *credential.Service, cfg Config) *Service {
	return &Service{Config: cfg, db: db, creds: creds, wake: make(chan struct{}, 1)}
}

// 谁能做什么。

func canEdit(u *identity.User, owners []string) error {
	if u.Is(identity.Editor) || u.Owns(owners) {
		return nil
	}
	return store.Problemf(403, "仅管理员、编辑者和负责人可以修改")
}

func canApprove(u *identity.User, owners []string) error {
	if u.Is() || u.Owns(owners) {
		return nil
	}
	return store.Problemf(403, "仅管理员和上游服务的负责人可以审核")
}

func need(u *identity.User, role string) error {
	if u.Is(role) {
		return nil
	}
	return store.Problemf(403, "无权执行该操作")
}

// list 保证存进库里的不是 null。
func list[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// text 清理人填的多行文字：统一换行，去掉首尾空白。
func text(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }

func byName[T any](name func(T) string) func(a, b T) int {
	return func(a, b T) int { return cmp.Compare(name(a), name(b)) }
}

// IsOwner 报告这个人是不是某个服务、MCP Server 或智能体的负责人，包括已找到、还没添加的服务。负责人不一定有查看权限，但要能看到自己负责的内容。
func (s *Service) IsOwner(ctx context.Context, u *identity.User) (bool, error) {
	mine := []string{u.Name}
	for _, r := range u.All() {
		mine = append(mine, "role:"+r)
	}
	return store.Value[bool](ctx, s.db, `select exists (select 1 from sources where owners && $1) or exists (select 1 from servers where owners && $1) or exists (select 1 from agents where owners && $1)
		or exists (select 1 from found f join discoveries d on d.id = f.discovery_id where f.state = 'new' and case when d.trust_owners and f.owners <> '{}' then f.owners else d.owners end && $1)`, mine)
}
