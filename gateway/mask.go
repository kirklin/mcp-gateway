package gateway

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Mask 说明把返回内容里的哪些东西盖掉，再交给模型。
type Mask struct {
	Types  []string `json:"types"`            // 按内容识别，取值见 MaskTypes
	Fields []string `json:"fields,omitempty"` // 按字段名识别，整个值都盖掉。不分大小写，忽略 _ 和 -
}

// MaskTypes 是能按内容识别的种类。
var MaskTypes = []string{"id", "card", "secret", "phone", "email"}

// DefaultMask 默认盖掉身份证号、银行卡号和各种密钥。
// 手机号和邮箱是很多业务的正常内容，盖掉会让工具没法用，所以默认不动。
func DefaultMask() Mask {
	return Mask{
		Types: []string{"id", "card", "secret"},
		Fields: []string{
			"password", "passwd", "pwd", "secret", "client_secret", "access_token", "refresh_token",
			"id_token", "api_key", "private_key", "secret_key", "access_key_secret", "id_card", "id_card_no",
		},
	}
}

const hidden = "[已脱敏]"

// masker 是编译好的 Mask。
type masker struct {
	types  map[string]bool
	fields map[string]bool
}

func (m Mask) compile() *masker {
	c := &masker{types: map[string]bool{}, fields: map[string]bool{}}
	for _, t := range m.Types {
		c.types[t] = true
	}
	for _, f := range m.Fields {
		if f = plainKey(f); f != "" {
			c.fields[f] = true
		}
	}
	return c
}

func plainKey(s string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "", " ", "").Replace(s))
}

// raw 处理一段 JSON。没有要盖的就原样返回，不改变字段顺序。
func (m *masker) raw(in json.RawMessage) json.RawMessage {
	var v any
	if len(in) == 0 || decode(in, &v) != nil {
		return in
	}
	if v, changed := m.value(v); changed {
		if out, err := json.Marshal(v); err == nil {
			return out
		}
	}
	return in
}

// text 处理一段文字。很多 MCP server 把 JSON 放在文字里，所以先当 JSON 试一次，字段名才有用。
func (m *masker) text(s string) string {
	if t := strings.TrimSpace(s); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		var v any
		if json.Valid([]byte(t)) && decode([]byte(t), &v) == nil {
			return string(m.raw(json.RawMessage(t)))
		}
	}
	out, _ := m.str(s)
	return out
}

// result 处理上游 MCP server 的结果。图片和音频不看。
func (m *masker) result(res *mcp.CallToolResult) {
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			c.Text = m.text(c.Text)
		case *mcp.EmbeddedResource:
			if c.Resource != nil {
				c.Resource.Text = m.text(c.Resource.Text)
			}
		}
	}
	if res.StructuredContent != nil {
		if raw, err := json.Marshal(res.StructuredContent); err == nil {
			if out := m.raw(raw); string(out) != string(raw) {
				res.StructuredContent = out
			}
		}
	}
}

func (m *masker) value(v any) (any, bool) {
	changed := false
	switch v := v.(type) {
	case map[string]any:
		for k, child := range v {
			var c bool
			if m.fields[plainKey(k)] && child != nil {
				v[k], c = hidden, true
			} else {
				v[k], c = m.value(child)
			}
			changed = changed || c
		}
		return v, changed
	case []any:
		for i, child := range v {
			var c bool
			v[i], c = m.value(child)
			changed = changed || c
		}
		return v, changed
	case string:
		return first2(m.str(v))
	case json.Number:
		if s := m.digits(string(v)); s != string(v) {
			return s, true
		}
	}
	return v, false
}

func first2(s string, changed bool) (any, bool) { return s, changed }

func (m *masker) str(s string) (string, bool) {
	out := s
	if m.types["secret"] {
		out = secrets.ReplaceAllString(out, hidden)
		out = urlPassword.ReplaceAllString(out, "${1}"+hidden+"@")
	}
	if m.types["email"] {
		out = email.ReplaceAllStringFunc(out, func(e string) string {
			at := strings.LastIndexByte(e, '@')
			return e[:1] + "***" + e[at:]
		})
	}
	if m.types["id"] || m.types["card"] || m.types["phone"] {
		out = m.digits(out)
	}
	return out, out != s
}

var (
	email       = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	urlPassword = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]*:)[^/\s@]+@`)
	// secrets 是常见密钥的固定格式：私钥、JWT、各家云和代码平台的 key。
	secrets = regexp.MustCompile(strings.Join([]string{
		`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`,
		`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`,
		`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`, `\bLTAI[0-9A-Za-z]{12,26}\b`, `\bAKID[0-9A-Za-z]{32}\b`, `\bAIza[0-9A-Za-z_-]{35}`,
		`\bgh[pousr]_[A-Za-z0-9]{36,}`, `\bgithub_pat_[A-Za-z0-9_]{22,}`, `\bglpat-[A-Za-z0-9_-]{20,}`, `\bnpm_[A-Za-z0-9]{36}`,
		`\bxox[abeprs]-[A-Za-z0-9-]{10,}`, `\bsk-[A-Za-z0-9_-]{20,}`, `\b[sr]k_live_[0-9A-Za-z]{16,}`, `\bmgw_[A-Z2-7]{20,}`,
	}, "|"))
	// groups 是一串用空格或短横隔开的数字，例如 6222 0212 3456 7890。
	groups = regexp.MustCompile(`[0-9]+(?:[ -][0-9]+)*[Xx]?`)
)

// digits 盖掉文字里的身份证号、银行卡号和手机号。号码可能连着写，也可能分段写。
func (m *masker) digits(s string) string {
	if len(s) < 11 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range groups.FindAllStringIndex(s, -1) {
		i, j := loc[0], loc[1]
		if j-i < 11 || i > 0 && wordByte(s[i-1]) || j < len(s) && wordByte(s[j]) { // 长编号里的一段，不是独立的号码
			continue
		}
		b.WriteString(s[last:i])
		b.WriteString(m.run(s[i:j]))
		last = j
	}
	if last == 0 {
		return s
	}
	return b.String() + s[last:]
}

func wordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// run 处理一串数字段：从左到右，把连着的几段拼起来看是不是某种号码。
func (m *masker) run(s string) string {
	var parts, seps []string
	for rest := s; ; {
		i := strings.IndexAny(rest, " -")
		if i < 0 {
			parts = append(parts, rest)
			break
		}
		parts, seps = append(parts, rest[:i]), append(seps, rest[i:i+1])
		rest = rest[i+1:]
	}
	var out strings.Builder
	for i := 0; i < len(parts); {
		n := 1
		text := parts[i]
		for k := min(len(parts), i+6); k > i; k-- {
			if masked, ok := m.number(strings.Join(parts[i:k], "")); ok {
				text, n = masked, k-i
				break
			}
		}
		out.WriteString(text)
		if i += n; i < len(parts) {
			out.WriteString(seps[i-1])
		}
	}
	return out.String()
}

func (m *masker) number(n string) (string, bool) {
	switch {
	case m.types["id"] && isIDCard(n), m.types["card"] && isBankCard(n):
		return "****" + n[len(n)-4:], true
	case m.types["phone"] && isPhone(strings.TrimPrefix(n, "86")):
		n = strings.TrimPrefix(n, "86")
		return n[:3] + "****" + n[7:], true
	}
	return n, false
}

func isPhone(n string) bool { return len(n) == 11 && n[0] == '1' && n[1] >= '3' && allDigits(n) }

var idCard = regexp.MustCompile(`^[1-8]\d{5}(?:18|19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[\dXx]$`)

// isIDCard 按国标核对 18 位身份证号：地区、出生日期和最后的校验位都要对。
func isIDCard(n string) bool {
	if len(n) != 18 || !idCard.MatchString(n) {
		return false
	}
	sum := 0
	for i, w := range []int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2} {
		sum += int(n[i]-'0') * w
	}
	return "10X98765432"[sum%11] == strings.ToUpper(n[17:])[0]
}

// isBankCard 核对卡号的开头、长度和校验位。只核对校验位的话，十个订单号里就会误伤一个。
func isBankCard(n string) bool {
	if !allDigits(n) || !slices.ContainsFunc(cards, func(c cardKind) bool {
		return strings.HasPrefix(n, c.prefix) && len(n) >= c.min && len(n) <= c.max
	}) {
		return false
	}
	sum := 0
	for i := range len(n) {
		d := int(n[len(n)-1-i] - '0')
		if i%2 == 1 {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return sum%10 == 0
}

type cardKind struct {
	prefix   string
	min, max int
}

var cards = []cardKind{
	{"62", 16, 19}, {"60", 16, 19}, {"65", 16, 16}, // 银联和 Discover
	{"4", 16, 16}, {"34", 15, 15}, {"37", 15, 15}, {"35", 16, 16},
	{"51", 16, 16}, {"52", 16, 16}, {"53", 16, 16}, {"54", 16, 16}, {"55", 16, 16}, {"22", 16, 16},
}

func allDigits(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(c rune) bool { return c < '0' || c > '9' })
}
