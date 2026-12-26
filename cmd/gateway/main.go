// gateway 是 MCP 网关的全部程序。子命令见 usage。
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata" // 统计按看的人所在的时区切分，发布的镜像里没有系统自带的时区数据
)

const usage = `用法：gateway <命令> [参数]

  serve    启动网关。通过环境变量配置，加 -h 可查看全部配置
  dev      在本机试用，自带数据库和示例服务
  preview  预览接口定义可生成的工具，无需数据库
  user     添加本地账号，或重置已有账号的密码
  keygen   生成主密钥
  rekey    轮换主密钥后，重新加密数据库中的密钥和令牌

每个命令加 -h 可查看参数。`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // 收到一次信号就开始收尾，再按一次 Ctrl-C 直接退出
	commands := map[string]func(context.Context, []string) error{
		"serve": serveCommand, "dev": devCommand, "preview": previewCommand, "user": userCommand, "keygen": keygenCommand, "rekey": rekeyCommand,
	}
	name, args := "", []string(nil)
	if len(os.Args) > 1 {
		name, args = os.Args[1], os.Args[2:]
	}
	var err error
	switch run := commands[name]; {
	case run != nil:
		err = run(ctx, args)
	case name == "help" || name == "-h" || name == "--help":
		fmt.Println(usage)
	case name == "":
		err = errors.New(usage)
	default:
		err = fmt.Errorf("没有 %s 命令。\n\n%s", name, usage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
