// Package localpg 在本机启动一个 Postgres，给试用和测试用。正式部署不要用它。
package localpg

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"

	embedded "github.com/fergusstrange/embedded-postgres"
)

// Version 是用的 Postgres 版本。
const Version = "18.7.0"

// CacheDir 是下载的 Postgres 放在哪儿，可以用 GATEWAY_PG_CACHE 改。
func CacheDir() string {
	if dir := os.Getenv("GATEWAY_PG_CACHE"); dir != "" {
		return dir
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "mcp-gateway", "postgres")
}

func binaries() string { return filepath.Join(CacheDir(), "bin-"+Version) }

// Ready 报告 Postgres 是不是已经下载并解压好了。
func Ready() bool {
	_, err := os.Stat(filepath.Join(binaries(), "bin", "pg_ctl"))
	return err == nil
}

// Start 启动一个只监听本机的 Postgres，数据放在 dir。没下载过的话会先下载，约 70 MB。
// port 为 0 表示随便找一个空闲端口。
func Start(dir string, port uint32, params map[string]string) (dsn string, stop func() error, err error) {
	if port == 0 {
		if port, err = freePort(); err != nil {
			return "", nil, err
		}
	}
	data := filepath.Join(dir, "data")
	if _, err := os.Stat(filepath.Join(data, "postmaster.pid")); err == nil && Ready() {
		// 上次没有正常退出，数据库可能还在后台跑着，先把它停掉。没在跑的话，这一步什么也不做。
		exec.Command(filepath.Join(binaries(), "bin", "pg_ctl"), "stop", "-w", "-m", "fast", "-D", data).Run()
	}
	pg := embedded.NewDatabase(embedded.DefaultConfig().Version(Version).Port(port).
		CachePath(CacheDir()).BinariesPath(binaries()).
		RuntimePath(filepath.Join(dir, "run")).DataPath(data).
		Locale("C").Encoding("UTF8").Logger(io.Discard).StartParameters(params))
	if err := pg.Start(); err != nil {
		return "", nil, fmt.Errorf("启动本机 Postgres 失败：%w", err)
	}
	return fmt.Sprintf("postgres://postgres:postgres@127.0.0.1:%d/postgres?sslmode=disable", port), pg.Stop, nil
}

func freePort() (uint32, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return uint32(l.Addr().(*net.TCPAddr).Port), nil
}
