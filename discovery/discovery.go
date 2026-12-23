// Package discovery 在公司现有的系统里找服务，省得一个个手工添加。
//
// 这里只管找。找到的服务和手工添加的一样，读出的工具都要审核后才能用。
// 要接别的系统，例如公司自己的接口仓库，实现 Finder 就行。
package discovery

import (
	"context"
	"errors"
	"strings"
	"unicode"

	"mcp-gateway/gateway"
)

// Entry 是找到的一个服务。
type Entry struct {
	Key         string            `json:"key"` // 在这个来源里不变的编号。名称和地址改了，靠它认出是同一个服务
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Protocol    string            `json:"protocol"`
	URL         string            `json:"url"`
	Options     map[string]string `json:"options"`
	Owners      []string          `json:"owners"`
}

// Query 说明去哪里找。
type Query struct {
	URL        string
	Namespaces []string // 只看这些命名空间，空表示全部
	Credential gateway.Credential
}

// Finder 列出一个来源里现有的全部服务。skipped 是认不出的服务和原因，要报出来，不能悄悄丢掉。
type Finder interface {
	Find(ctx context.Context, q Query) (found []Entry, skipped []string, err error)
}

// Tidy 清理一个服务的信息，并检查该有的有没有。这些内容来自别的系统，不能太信。
func Tidy(e *Entry) error {
	e.Name, e.Description = clean(e.Name, 100), clean(e.Description, 500)
	e.Protocol, e.URL = clean(e.Protocol, 20), clean(e.URL, 2000)
	if e.Key = clean(e.Key, 500); e.Key == "" {
		e.Key = e.Name
	}
	if e.Name == "" {
		e.Name = clean(e.Key, 100)
	}
	switch {
	case e.Name == "":
		return errors.New("缺少名称")
	case e.Protocol == "":
		return errors.New("缺少协议类型")
	case e.URL == "":
		return errors.New("缺少地址")
	case len(e.Options) > 20 || len(e.Owners) > 20:
		return errors.New("选项或负责人过多")
	}
	options := map[string]string{}
	for k, v := range e.Options {
		if k, v = clean(k, 100), clean(v, 2000); k != "" && v != "" {
			options[k] = v
		}
	}
	owners := []string{}
	for _, o := range e.Owners {
		if o = clean(o, 100); o != "" {
			owners = append(owners, o)
		}
	}
	e.Options, e.Owners = options, owners
	return nil
}

// clean 去掉首尾空白和控制字符，太长就截断。
func clean(s string, most int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return ' '
		}
		return r
	}, s))
	if runes := []rune(s); len(runes) > most {
		s = strings.TrimSpace(string(runes[:most]))
	}
	return s
}
