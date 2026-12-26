package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"mcp-gateway/credential"
	"mcp-gateway/gateway"
	"mcp-gateway/identity"
)

// snapshot 是处理 agent 请求要用到的全部配置。存一份在本机，数据库连不上时也能启动。
// 文件整个加密，没有主密钥就看不了，也改不了。
type snapshot struct {
	Release     gateway.Release   `json:"release"`
	Policies    []identity.Policy `json:"policies"`
	Credentials credential.Config `json:"credentials"`
	SavedAt     time.Time         `json:"savedAt"`
}

const forSnapshot = "snapshot"

// use 换上新内容。没变的部分不动。有的工具或凭证坏了，其他的照常换上，并把问题报出来。
func (a *app) use(next snapshot, save bool) error {
	var errs []error
	changed := !a.ready.Load()
	if newer(next.Release, a.seen.Release) || !a.ready.Load() {
		errs = append(errs, a.gateway.Load(next.Release))
		slog.Info("线上配置已更新", "version", next.Release.Version, "servers", len(next.Release.Servers))
		changed = true
	}
	if !same(next.Policies, a.seen.Policies) || !a.ready.Load() {
		a.identity.SetPolicies(next.Policies)
		changed = true
	}
	if !same(next.Credentials, a.seen.Credentials) || !a.ready.Load() {
		errs = append(errs, a.creds.Use(next.Credentials))
		changed = true
	}
	if changed && save {
		next.SavedAt = time.Now()
		if a.Snapshot != "" {
			if err := a.save(next); err != nil {
				slog.Warn("保存线上版本快照失败，重启时需连接数据库", "file", a.Snapshot, "err", err)
			}
		}
	}
	a.seen = next
	a.ready.Store(true)
	return errors.Join(errs...)
}

// newer 报告线上的内容有没有变。编号也要比，因为存档可能是旧版网关留下的，那时版本号的算法不一样。
func newer(next, seen gateway.Release) bool {
	return next.Version != seen.Version || !slices.EqualFunc(next.Servers, seen.Servers, func(a, b gateway.Server) bool { return a.ID == b.ID })
}

func same(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func (a *app) save(s snapshot) error {
	sealed, err := a.db.Seal(forSnapshot, s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(a.Snapshot), ".snapshot-*") // 只有自己能读
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(sealed)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), a.Snapshot) // 要么是旧的，要么是新的，不会只写了一半
}

func (a *app) restore() error {
	sealed, err := os.ReadFile(a.Snapshot)
	if err != nil {
		return err
	}
	var s snapshot
	if err := a.db.Unseal(forSnapshot, sealed, &s); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.use(s, false)
}
