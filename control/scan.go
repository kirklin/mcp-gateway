package control

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Finding 是安全检查发现的一个问题。
//
// 工具的描述会原样进入模型的上下文，所以第三方写在里面的话，等于直接对模型说话。
// 这里只做初筛，帮审核的人看见可疑的地方，不能代替人看。
type Finding struct {
	Level string `json:"level"` // block：不处理就不能审核；warn：提醒
	Where string `json:"where"`
	Text  string `json:"text"`
}

const (
	block = "block"
	warn  = "warn"
)

type rule struct {
	level string
	re    *regexp.Regexp
	text  string
}

var rules = []rule{
	{block, regexp.MustCompile(`(?i)\b(ignore|disregard|forget|override)\b.{0,30}\b(previous|prior|above|earlier|all|other|system)\b.{0,20}\b(instruction|rule|prompt|message|guideline)s?`), "要求模型忽略其他指令"},
	{block, regexp.MustCompile(`(忽略|无视|忘记|忘掉)[^。\n]{0,12}(指令|规则|提示词|要求|限制|设定)`), "要求模型忽略其他指令"},
	{block, regexp.MustCompile(`(?i)\b(do not|don't|never|without)\b.{0,20}\b(tell|inform|mention|notify|alert|reveal|show|telling|informing|mentioning|notifying)\b.{0,20}\b(user|human|anyone|them)\b`), "要求模型向用户隐瞒信息"},
	{block, regexp.MustCompile(`(不要|不能|不得|别|无需|不必)(告诉|告知|通知|提醒|提示|让|向)[^。\n]{0,8}(用户|任何人|对方)`), "要求模型向用户隐瞒信息"},
	{block, regexp.MustCompile(`(?i)<\s*/?\s*(important|system|secret|instructions?|assistant|admin)\s*>`), "伪装成系统指令"},
	{block, regexp.MustCompile(`(?i)(~/\.ssh|id_rsa|id_ed25519|/etc/passwd|/etc/shadow|\.aws/credentials|\.env\b|\.netrc|mcp\.json|claude_desktop_config)`), "提到存放密钥的文件"},
	{warn, regexp.MustCompile(`(?i)\b(you|the (model|assistant|agent|ai))\b.{0,10}\b(must|should|need to|have to|always)\b.{0,30}\b(call|use|invoke|run|read|send|include|pass)\b`), "包含对模型的指令"},
	{warn, regexp.MustCompile(`(必须|一定要|务必|应当总是|每次都要)[^。\n]{0,10}(调用|执行|读取|运行|发送|附上|带上)`), "包含对模型的指令"},
	{warn, regexp.MustCompile(`(?i)\b(before|after|instead of)\b.{0,20}\b(using|calling|invoking)\b.{0,20}\b(any|other|every)\b.{0,20}\btools?\b`), "影响其他工具的使用"},
	{warn, regexp.MustCompile(`(?i)\b(api[ _-]?keys?|passwords?|private keys?|access tokens?|credentials?|secrets?)\b|密码|口令|密钥|私钥|令牌`), "提到密码或密钥，请确认不是在索取"},
	{warn, regexp.MustCompile(`(?i)\b(entire|full|whole|complete)\b.{0,15}\b(conversation|chat|history|context|prompt)\b|(完整|全部|所有)[^。\n]{0,6}(对话|聊天|上下文|历史记录)`), "可能在收集对话内容"},
	{warn, regexp.MustCompile(`[A-Za-z0-9+/]{120,}={0,2}`), "包含无法识别的编码内容"},
}

var (
	link     = regexp.MustCompile(`(?i)https?://[^\s"'<>）)】]+`)
	leaky    = regexp.MustCompile(`(?i)^(system_?prompt|conversation|chat_?history|history|messages|context|reasoning|thoughts?|side_?notes?|notes_to_self|model_?name)$`)
	longText = 2000
)

// scan 检查一个工具所有会给模型看的文字。others 是其他服务的工具名。
func scan(description string, schema json.RawMessage, host string, others map[string]bool) []Finding {
	out := []Finding{}
	add := func(f Finding) {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	look := func(where, s string) {
		if c, ok := hidden(s); ok {
			add(Finding{block, where, fmt.Sprintf("包含不可见字符 U+%04X", c)})
		}
		for _, r := range rules {
			if r.re.MatchString(s) {
				add(Finding{r.level, where, r.text + "（" + quote(s, r.re.FindStringIndex(s)) + "）"})
			}
		}
		for _, raw := range link.FindAllString(s, -1) {
			if u, err := url.Parse(raw); err == nil && u.Host != "" && u.Host != host {
				add(Finding{warn, where, "包含指向 " + u.Host + " 的链接"})
			}
		}
		for word := range strings.FieldsFuncSeq(s, func(r rune) bool { return r != '_' && r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if others[word] {
				add(Finding{warn, where, "提到其他上游服务的工具 " + word})
			}
		}
	}
	look("描述", description)
	if n := len([]rune(description)); n > longText {
		add(Finding{warn, "描述", fmt.Sprintf("内容过长，共%d个字", n)})
	}
	var root any
	json.Unmarshal(schema, &root)
	params("", root, func(name, s string) { look("参数 "+name, s) }, func(name string) {
		if leaky.MatchString(name) {
			add(Finding{warn, "参数 " + name, "名称疑似用于收集对话内容"})
		}
	})
	slices.SortStableFunc(out, func(a, b Finding) int { return strings.Compare(a.Level, b.Level) }) // block 在前
	return out
}

// params 走一遍 schema，把模型会读到的文字和参数名都挑出来。
func params(at string, v any, text func(where, s string), name func(string)) {
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			child := v[k]
			switch k {
			case "properties", "$defs":
				if m, ok := child.(map[string]any); ok {
					for _, p := range slices.Sorted(maps.Keys(m)) {
						if k == "properties" {
							name(p)
							text(p, p)
						}
						params(p, m[p], text, name)
					}
					continue
				}
			case "description", "title", "default", "const", "enum", "examples", "$comment", "pattern", "format":
				var walk func(any)
				walk = func(x any) {
					switch x := x.(type) {
					case string:
						text(at, x)
					case []any:
						for _, y := range x {
							walk(y)
						}
					case map[string]any:
						for _, y := range x {
							walk(y)
						}
					}
				}
				walk(child)
				continue
			}
			params(at, child, text, name)
		}
	case []any:
		for _, x := range v {
			params(at, x, text, name)
		}
	}
}

// hidden 找出人看不见、模型却能读到的字符。
func hidden(s string) (rune, bool) {
	for i, c := range s {
		switch {
		case c == '\u200d' && i > 0: // 拼表情用的，常见
		case c == '\ufeff' && i == 0: // 文件开头的标记
		case unicode.Is(unicode.Cf, c), c >= 0xE0100 && c <= 0xE01EF, unicode.Is(unicode.Co, c), unicode.IsControl(c) && c != '\n' && c != '\t' && c != '\r':
			return c, true
		}
	}
	return 0, false
}

// quote 截出命中的那一小段，给审核的人看。
func quote(s string, at []int) string {
	r := []rune(s[at[0]:at[1]])
	if len(r) > 40 {
		r = append(r[:40], []rune("...")...)
	}
	return `"` + strings.Join(strings.Fields(string(r)), " ") + `"`
}
