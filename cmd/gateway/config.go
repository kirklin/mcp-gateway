package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	"mcp-gateway/identity"
	"mcp-gateway/protocol/egress"
	"mcp-gateway/store"
)

// config 是 serve 的全部配置。
type config struct {
	DatabaseURL   string
	BaseURL       string
	Secrets       [][]byte
	Addr, OpsAddr string
	Role          string // all、data 或 control
	AdminPassword string
	OIDC          *identity.OIDC
	SignUp        bool
	Mesh          *egress.Mesh
	Snapshot      string
	AuditDays     int
	IPHeader      string
	TwoPerson     bool
	Drain         time.Duration
}

const settings = `以下配置通过环境变量设置：

必填
  DATABASE_URL        Postgres 地址，例如 postgres://user:pass@db:5432/mcp_gateway
  BASE_URL            对外地址，例如 https://mcp.example.com。除本机外，需使用 https
  GATEWAY_SECRETS     主密钥，使用 gateway keygen 生成，所有副本需保持一致。更换时，将新密钥写在最前面，用逗号分隔

登录
  ADMIN_PASSWORD      暂无用户时，使用该密码添加管理员 admin
  SIGNUP              是否允许自行注册本地账号，注册后需由管理员审核。设为 true 或 false，默认仅在未设置企业 IdP 时允许
  OIDC_ISSUER         企业 IdP 的 Issuer 地址，例如 https://sso.example.com/realms/main
  OIDC_CLIENT_ID      在企业 IdP 中注册的客户端 ID。回调地址填写 BASE_URL/login/callback
  OIDC_CLIENT_SECRET  客户端密钥
  OIDC_SCOPES         权限范围，多个用空格分隔。默认为 openid profile email
  OIDC_NAME_CLAIM     用户名对应的 claim。默认为 email
  OIDC_ROLES_CLAIM    角色对应的 claim，例如 realm_access.roles。默认为 roles
  OIDC_ROLE_MAP       用户组与角色的映射，例如 platform=admin,dev=viewer
  OIDC_AUDIENCE       智能体直接使用企业 IdP 签发的 JWT 时，令牌的受众（audience）

可选
  ADDR                对外监听地址。默认为 :8080
  OPS_ADDR            指标和健康检查的监听地址，请不要对外开放。默认为 :9090，设为 off 可关闭
  SNAPSHOT            线上版本的快照文件。设置后，数据库不可用时仍可启动
  AUDIT_DAYS          调用日志的保留天数。默认为90，0表示永久保留
  IP_HEADER           使用反向代理时，用户 IP 所在的请求头，例如 X-Forwarded-For
  TWO_PERSON          设为 true 后，提交人不能审核自己的变更
  DRAIN_SECONDS       收到退出信号后，继续接收新请求的秒数，以便负载均衡先将其移除。默认为5

服务网格（未设置时直连上游服务，多个地址之间自动负载均衡）
  MESH_ADDR           Sidecar 代理的地址，例如 127.0.0.1:15001。设置后，内部上游服务的请求均经该地址转发，登录和获取凭证的请求除外
  MESH_HEADERS        转发至 Sidecar 代理时添加的请求头，例如 X-Service={host},X-Caller=mcp-gateway。{host} 为服务的主机名
  MESH_BYPASS         不经过 Sidecar 代理的服务，格式与 NO_PROXY 相同，例如 .corp.example.com,10.0.0.0/8`

// readConfig 从环境变量读配置，一次把所有问题都列出来。
func readConfig(env func(string) string) (config, error) {
	c := config{DatabaseURL: env("DATABASE_URL"), Addr: or(env("ADDR"), ":8080"), OpsAddr: or(env("OPS_ADDR"), ":9090"), Role: "all", AdminPassword: env("ADMIN_PASSWORD"),
		Snapshot: env("SNAPSHOT"), IPHeader: env("IP_HEADER")}
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	number := func(name string, def int) int {
		n, err := strconv.Atoi(or(env(name), strconv.Itoa(def)))
		if err != nil || n < 0 {
			bad("%s 需为不小于0的整数", name)
		}
		return n
	}
	yes := func(name string) bool {
		v, err := strconv.ParseBool(or(env(name), "false"))
		if err != nil {
			bad("%s 需为 true 或 false", name)
		}
		return v
	}
	if c.DatabaseURL == "" {
		bad("未设置 DATABASE_URL")
	}
	if c.OpsAddr == "off" {
		c.OpsAddr = ""
	}
	var err error
	if c.BaseURL, err = checkBase(env("BASE_URL")); err != nil {
		bad("BASE_URL：%w", err)
	}
	if c.Secrets, err = store.ParseSecrets(env("GATEWAY_SECRETS")); err != nil {
		bad("GATEWAY_SECRETS：%w", err)
	}
	c.AuditDays, c.Drain = number("AUDIT_DAYS", 90), time.Duration(number("DRAIN_SECONDS", 5))*time.Second
	c.TwoPerson = yes("TWO_PERSON")
	// 用企业 SSO 的人不用注册，而且注册的用户名会和他们的重名，所以默认关掉
	c.SignUp = env("OIDC_ISSUER") == "" && env("SIGNUP") == "" || yes("SIGNUP")
	if issuer := env("OIDC_ISSUER"); issuer != "" {
		c.OIDC = &identity.OIDC{Issuer: issuer, ClientID: env("OIDC_CLIENT_ID"), ClientSecret: env("OIDC_CLIENT_SECRET"), Scopes: strings.Fields(env("OIDC_SCOPES")),
			NameClaim: env("OIDC_NAME_CLAIM"), RolesClaim: env("OIDC_ROLES_CLAIM"), Audience: env("OIDC_AUDIENCE"), RoleMap: map[string]string{}}
		if c.OIDC.ClientID == "" {
			bad("设置 OIDC_ISSUER 时，需同时设置 OIDC_CLIENT_ID")
		}
		for _, pair := range strings.FieldsFunc(env("OIDC_ROLE_MAP"), func(r rune) bool { return r == ',' }) {
			group, role, ok := strings.Cut(strings.TrimSpace(pair), "=")
			if !ok || group == "" || role == "" {
				bad("OIDC_ROLE_MAP 中的%q格式错误，正确的格式为 用户组=角色,用户组=角色", pair)
				continue
			}
			c.OIDC.RoleMap[group] = role
		}
	}
	if addr := env("MESH_ADDR"); addr != "" {
		c.Mesh = &egress.Mesh{Addr: addr, Bypass: env("MESH_BYPASS"), Headers: map[string]string{}}
		if host, port, err := net.SplitHostPort(addr); err != nil || host == "" || !isPort(port) {
			bad("MESH_ADDR 格式错误，正确的格式为 主机:端口，例如 127.0.0.1:15001")
		}
		for _, pair := range strings.FieldsFunc(env("MESH_HEADERS"), func(r rune) bool { return r == ',' }) {
			name, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
			if !ok || !httpguts.ValidHeaderFieldName(name) || value == "" || !httpguts.ValidHeaderFieldValue(value) {
				bad("MESH_HEADERS 中的%q格式错误，正确的格式为 名称=值,名称=值", pair)
				continue
			}
			c.Mesh.Headers[name] = value
		}
	} else if env("MESH_HEADERS") != "" || env("MESH_BYPASS") != "" {
		bad("设置 MESH_HEADERS 或 MESH_BYPASS 时，需同时设置 MESH_ADDR")
	}
	return c, errors.Join(errs...)
}

func isPort(s string) bool {
	n, err := strconv.ParseUint(s, 10, 16)
	return err == nil && n > 0
}

func or(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// checkBase 检查对外地址。令牌和密码都经过它，所以除了本机必须用 https。
func checkBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	switch {
	case raw == "":
		return "", errors.New("未设置")
	case err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "":
		return "", errors.New("格式错误，正确的格式为 https://mcp.example.com，不能包含路径")
	case u.Scheme == "https", u.Scheme == "http" && isLocal(u.Hostname()):
		return u.Scheme + "://" + strings.ToLower(u.Host), nil
	}
	return "", errors.New("需使用 https，仅在本机试用时可以使用 http")
}

func isLocal(host string) bool {
	ip, _ := netip.ParseAddr(host)
	return host == "localhost" || ip.IsLoopback()
}

func localAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && isLocal(host)
}
