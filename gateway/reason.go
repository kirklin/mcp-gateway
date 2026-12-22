package gateway

import (
	"regexp"
	"strings"
)

const timedOut = "上游服务响应超时"

// reasons 把常见的网络错误换成人话。
//
// 只能按文字认：gRPC 和 MCP 的库出错时只留下文字，没留下原来的错误。
var reasons = []struct {
	re   *regexp.Regexp
	text string
}{
	{regexp.MustCompile(`: (\p{Han}[^":]*)"?$`), "$1"}, // 网关自己的说明，外面包了一层英文
	{regexp.MustCompile(`lookup (\S+?)(?: on \S+)?: no such host`), "域名 $1 解析失败，请检查地址"},
	{regexp.MustCompile(`dial tcp (\S+): connect: connection refused`), "无法连接 $1，请检查地址和服务状态"},
	{regexp.MustCompile(`dial tcp (\S+): .*(?:no route to host|network is unreachable|timed out|i/o timeout)`), "无法连接 $1，请检查地址和网络"},
	{regexp.MustCompile(`rpc error: .*does not look like a TLS handshake`), "上游服务未启用 TLS，请关闭「启用 TLS」"},
	{regexp.MustCompile(`error reading server preface`), "无法建立 gRPC 连接，请检查地址和 TLS 设置"},
	{regexp.MustCompile(`server gave HTTP response to HTTPS client|does not look like a TLS handshake`), "上游服务不支持 HTTPS，请检查地址"},
	{regexp.MustCompile(`x509: certificate signed by unknown authority|x509: .*is not trusted`), "上游服务的 TLS 证书不受信任，请检查证书"},
	{regexp.MustCompile(`x509: certificate has expired or is not yet valid`), "上游服务的 TLS 证书已过期或未生效，请检查证书"},
	{regexp.MustCompile(`x509: certificate is (?:not )?valid for|x509: cannot validate certificate for`), "上游服务的 TLS 证书与主机名不匹配，请检查地址"},
	{regexp.MustCompile(`x509: ([^"]+)`), "上游服务的 TLS 证书无效（$1）"},
	{regexp.MustCompile(`deadline exceeded|DeadlineExceeded|i/o timeout|handshake timeout`), timedOut},
	{regexp.MustCompile(`connection reset|broken pipe|(?:^|: )(?:unexpected )?EOF$`), "连接中断，请检查服务状态"},
	{regexp.MustCompile(`unsupported protocol scheme|missing protocol scheme|first path segment in URL`), "地址需以 http:// 或 https:// 开头"},
	{regexp.MustCompile(`too many colons in address|missing port in address`), "地址格式需为 主机:端口"},
	{regexp.MustCompile(`^parse |no Host in request URL|invalid URL port`), "地址格式错误，请检查地址"},
	{regexp.MustCompile(`failed to decode response|unsupported content type`), "该地址不是 MCP Server，请检查地址"},
	{regexp.MustCompile(`rpc error: code = (\w+)`), "上游服务返回 $1"},
}

// refusals 是登录和授权时常见的错误代码（RFC 6749）：原因，以及接下来怎么做。
var refusals = map[string][2]string{
	"access_denied":           {"请求已被拒绝", ""},
	"invalid_grant":           {"授权已失效", "请重新授权"},
	"invalid_client":          {"客户端 ID 或密钥错误", "请联系管理员"},
	"unauthorized_client":     {"客户端无权使用", "请联系管理员"},
	"invalid_scope":           {"权限范围错误", "请联系管理员"},
	"invalid_request":         {"请求参数错误", "请联系管理员"},
	"server_error":            {"授权服务器暂不可用", "请稍后重试"},
	"temporarily_unavailable": {"授权服务器暂不可用", "请稍后重试"},
}

// Refusal 说明登录或授权被拒绝的原因。forUser 给用户看；detail 给管理员看，带着原来的代码。
func Refusal(code, desc string) (forUser, detail string) {
	raw := strings.TrimSpace(code)
	if desc = strings.TrimSpace(desc); desc != "" {
		raw += "：" + desc
	}
	r, ok := refusals[code]
	if !ok {
		return raw, raw
	}
	forUser = r[0]
	if r[1] != "" {
		forUser += "，" + r[1]
	}
	return forUser, r[0] + "（" + raw + "）"
}

// Reason 说明一次失败的原因，给管理员看。认不出的错误照原样返回。
func Reason(err error) string {
	s := err.Error()
	for _, r := range reasons {
		if at := r.re.FindStringSubmatchIndex(s); at != nil {
			return string(r.re.ExpandString(nil, r.text, s, at))
		}
	}
	return s
}
