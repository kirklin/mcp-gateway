// mgw 是网关的命令行，给开发者和编程智能体用。工具的定义和大段结果不进上下文，用到才看。
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

const usage = `在命令行中使用 MCP 网关的工具。

用法：mgw <命令> [参数]

  login   <网关地址>                       在浏览器中登录
  logout                                   退出登录，并吊销令牌
  status                                   查看当前网关和登录状态
  list    [server]                         查看全部 MCP Server，或其中的工具
  search  <用途>                           按用途查找工具
  show    <server>/<tool>                  查看工具的描述和参数
  call    <server>/<tool> [名称=值 ...]    调用工具
  guide                                    输出给智能体的使用说明

每个命令加 -h 可查看参数。

环境变量：
  MGW_URL    网关地址，优先于已保存的登录
  MGW_TOKEN  访问令牌，优先于已保存的登录。可在网关的「个人中心」中创建
  MGW_HOME   保存登录信息的目录
  BROWSER    打开网页的程序

退出码：
  0  成功
  1  工具返回错误，或其他错误
  2  命令或参数错误
  3  未登录，或登录已失效
  4  需要用户在浏览器中确认或授权，操作未执行
  5  网关不可用`

const (
	codeFailed = iota + 1
	codeUsage
	codeLogin
	codeUser
	codeGateway
)

// failure 是带退出码的错误。智能体靠退出码决定下一步，不用读文字。
type failure struct {
	code int
	text string
}

func (f *failure) Error() string { return f.text }

func failf(code int, format string, args ...any) error {
	return &failure{code, fmt.Sprintf(format, args...)}
}

// app 是一次运行。和外面打交道的东西都放在这里，测试时可以换掉。
type app struct {
	in       *bufio.Reader
	out, err io.Writer
	terminal bool // 有人在终端前，可以当场询问
	env      func(string) string
	home     string
	browse   func(url string) error
	http     *http.Client
	asked    string // 已经请用户打开的网页
}

type command struct {
	args, about string
	run         func(*app, context.Context, *flag.FlagSet, []string) error
}

var commands = map[string]command{
	"login":  {"<网关地址>", "在浏览器中登录。登录信息保存在本机，仅当前用户可读，有效期内自动续期。", (*app).login},
	"logout": {"", "退出登录，吊销令牌并删除本机的登录信息。", (*app).logout},
	"status": {"", "查看当前网关和登录状态。", (*app).status},
	"list":   {"[server]", "不填写时，查看全部 MCP Server。", (*app).list},
	"search": {"<用途>", "按用途查找工具，例如 mgw search 查询订单。", (*app).search},
	"show":   {"<server>/<tool>", "查看工具的描述和参数。", (*app).show},
	"call": {"<server>/<tool> [名称=值 ...]", `调用工具，例如 mgw call orders/refundOrder id=A1002 body.amountCents=100。

嵌套的参数用点号连接。数组用逗号分隔，或写成 JSON。
响应较大时，保存至文件，仅输出路径和结构。`, (*app).call},
	"guide": {"", "输出给智能体的使用说明，可添加至 AGENTS.md 或 CLAUDE.md。", (*app).guide},
}

func (a *app) run(ctx context.Context, args []string) error {
	name := ""
	if len(args) > 0 {
		name, args = args[0], args[1:]
	}
	switch name {
	case "":
		return failf(codeUsage, "%s", usage)
	case "help", "-h", "-help", "--help":
		fmt.Fprintln(a.out, usage)
		return nil
	}
	c, ok := commands[name]
	if !ok {
		return failf(codeUsage, "没有 %s 命令，加 -h 可查看全部命令", name)
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // 自带的提示是英文，自己写
	fs.Usage = func() {}
	err := c.run(a, ctx, fs, args)
	if !errors.Is(err, flag.ErrHelp) {
		return err
	}
	fmt.Fprintf(a.out, "%s\n\n%s\n", strings.TrimSpace("用法：mgw "+name+" "+c.args), c.about)
	title := "\n参数：\n"
	fs.VisitAll(func(f *flag.Flag) {
		value, about := flag.UnquoteUsage(f)
		fmt.Fprintf(a.out, "%s  --%s\n      %s\n", title, strings.TrimSpace(f.Name+" "+value), about)
		title = ""
	})
	return nil
}

// parse 解析参数，至多 most 个不带名称的。标准库遇到第一个不带名称的就停，但写在后面的也要认。
func parse(fs *flag.FlagSet, args []string, most int) ([]string, error) {
	var plain []string
	for {
		if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
			return nil, err
		} else if err != nil {
			text := err.Error()
			if name, ok := strings.CutPrefix(text, "flag provided but not defined: "); ok {
				text = "没有 -" + name + " 参数"
			} else if name, ok := strings.CutPrefix(text, "flag needs an argument: "); ok {
				text = "请填写 -" + name + " 的内容"
			} else {
				text = "参数格式错误：" + text
			}
			return nil, failf(codeUsage, "%s，加 -h 可查看用法", text)
		}
		if fs.NArg() == 0 {
			break
		}
		plain, args = append(plain, fs.Arg(0)), fs.Args()[1:]
	}
	if most >= 0 && len(plain) > most {
		return nil, failf(codeUsage, "多余的参数 %s，加 -h 可查看用法", plain[most])
	}
	return plain, nil
}

// readLine 读一行。读的时候按 Ctrl-C 也能退出。
func (a *app) readLine(ctx context.Context) (string, error) {
	type answer struct {
		line string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		line, err := a.in.ReadString('\n')
		if err == io.EOF && line != "" {
			err = nil
		}
		got <- answer{strings.TrimSpace(line), err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case g := <-got:
		return g.line, g.err
	}
}

// isTerminal 报告 f 是不是终端。/dev/null 也是字符设备，要排除掉：智能体常把标准输入接到那里。
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(info, null)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // 再按一次 Ctrl-C 直接退出
	home := os.Getenv("MGW_HOME")
	if home == "" {
		if dir, err := os.UserConfigDir(); err == nil {
			home = filepath.Join(dir, "mgw")
		}
	}
	a := &app{
		in: bufio.NewReader(os.Stdin), out: os.Stdout, err: os.Stderr, terminal: isTerminal(os.Stdin) && isTerminal(os.Stderr),
		env: os.Getenv, home: home, browse: browse, http: newClient(),
	}
	err := a.run(ctx, os.Args[1:])
	if err == nil {
		return
	}
	code := codeFailed
	if f := (*failure)(nil); errors.As(err, &f) {
		code, err = f.code, f
	} else if ctx.Err() != nil {
		code, err = 130, errors.New("已取消")
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(code)
}
