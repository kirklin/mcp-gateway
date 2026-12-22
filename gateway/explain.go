package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Argument 是一个参数给用户看的样子。
type Argument struct {
	Name  string // 参数本来的名字
	Label string // 给用户看的名字，取自参数的说明。没有合适的就用本来的名字
	Hint  string // 说明里剩下的部分，例如单位
	Value string
	raw   json.RawMessage
}

// Explanation 说明一次调用要做什么，请用户确认时用。
type Explanation struct {
	Title string // 工具说明的第一行，例如"退款"
	More  string // 工具说明的第二行，多半写着后果
	Args  []Argument
}

// Explain 说明一次调用。工具已经下线的话，没有标题，参数用本来的名字。
func (g *Gateway) Explain(server, name string, args json.RawMessage) Explanation {
	t := g.current.Load().tool(server, name)
	if t == nil {
		t = &tool{}
	}
	return t.explain(args)
}

func (t *tool) explain(args json.RawMessage) (e Explanation) {
	title, more, _ := strings.Cut(strings.TrimSpace(t.Description), "\n")
	more, _, _ = strings.Cut(strings.TrimSpace(more), "\n")
	e.Title, e.More = strings.TrimSpace(title), clip(strings.TrimSpace(more), 100)
	var root map[string]any
	json.Unmarshal(t.InputSchema, &root)
	used := map[string]int{}
	var add func(path string, schema map[string]any, raw json.RawMessage)
	add = func(path string, schema map[string]any, raw json.RawMessage) {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields); len(fields) > 0 || path == "" { // 逐个列出里面的字段。HTTP 接口的请求内容就都在 body 里
			for _, k := range slices.Sorted(maps.Keys(fields)) {
				add(strings.TrimPrefix(path+"."+k, "."), property(root, schema, k, 5), fields[k])
			}
			return
		}
		a := Argument{Name: path, Value: plain(raw), raw: raw}
		desc, _ := schema["description"].(string)
		a.Label, a.Hint = label(desc)
		used[a.Label]++
		e.Args = append(e.Args, a)
	}
	add("", root, args)
	for i, a := range e.Args {
		if a.Label == "" || used[a.Label] > 1 { // 两个参数同名的话分不清，都用本来的名字
			e.Args[i].Label = a.Name
		}
	}
	return e
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// property 找出一个字段的 schema。它可能在引用的定义里，也可能在 allOf 这样的组合里。
func property(root, schema map[string]any, key string, depth int) map[string]any {
	schema = resolve(root, schema)
	props, _ := schema["properties"].(map[string]any)
	if s, ok := props[key].(map[string]any); ok {
		return resolve(root, s)
	}
	for _, group := range []string{"allOf", "anyOf", "oneOf"} {
		parts, _ := schema[group].([]any)
		for _, part := range parts {
			if m, _ := part.(map[string]any); m != nil && depth > 0 {
				if s := property(root, m, key, depth-1); s != nil {
					return s
				}
			}
		}
	}
	return nil
}

// resolve 换成引用的定义。字段自己写了说明的，以自己的为准。
func resolve(root, schema map[string]any) map[string]any {
	ref, _ := schema["$ref"].(string)
	group, name, ok := strings.Cut(strings.TrimPrefix(ref, "#/"), "/")
	if !ok {
		return schema
	}
	defs, _ := root[group].(map[string]any)
	out := map[string]any{}
	if target, ok := defs[name].(map[string]any); ok {
		maps.Copy(out, target)
	}
	maps.Copy(out, schema)
	return out
}

// notName 匹配不能当名字的开头，例如"不填写时，返回全部"的前半句。
var notName = regexp.MustCompile(`^(如|若|默认)|[时后]$`)

// label 从参数的说明里取出名字和补充说明，例如"退款金额，单位为分"。
func label(desc string) (name, hint string) {
	desc, _, _ = strings.Cut(strings.TrimSpace(desc), "\n")
	i := strings.IndexAny(desc, "，,。；;：:（(")
	if i < 0 {
		i = len(desc)
	}
	name, hint = strings.TrimSpace(desc[:i]), strings.Trim(desc[i:], "，,。；;：: ")
	if name == "" || utf8.RuneCountInString(name) > 16 || notName.MatchString(name) {
		return "", ""
	}
	for _, pair := range [][2]string{{"（", "）"}, {"(", ")"}} {
		if in, ok := strings.CutPrefix(hint, pair[0]); ok && strings.Index(in, pair[1]) == len(in)-len(pair[1]) {
			hint = strings.TrimSuffix(in, pair[1])
		}
	}
	if strings.HasPrefix(hint, "例如") || strings.HasPrefix(hint, "默认") { // 值已经有了，举例只会让人看错
		hint = ""
	}
	return name, hint
}

// plain 把一个 JSON 值写成人看得懂的样子。复杂的结构还是写成 JSON。
func plain(raw json.RawMessage) string {
	var v any
	if decode(raw, &v) != nil {
		return visible(string(raw))
	}
	if s, ok := scalar(v); ok {
		return visible(s)
	}
	if items, ok := v.([]any); ok {
		var out []string
		for _, x := range items {
			if s, ok := scalar(x); ok {
				out = append(out, s)
			}
		}
		if len(out) == len(items) {
			return visible(strings.Join(out, "、"))
		}
	}
	var b bytes.Buffer
	json.Indent(&b, raw, "", "  ")
	return visible(b.String())
}

func scalar(v any) (string, bool) {
	switch v := v.(type) {
	case nil:
		return "（空）", true
	case bool:
		if v {
			return "是", true
		}
		return "否", true
	case json.Number:
		return v.String(), true
	case string:
		if v == "" {
			return "（空）", true
		}
		return v, true
	case []any:
		return "（空）", len(v) == 0
	case map[string]any:
		return "（空）", len(v) == 0
	}
	return "", false
}

// visible 把看不见的、会打乱显示顺序的字符写成编码，免得用户看到的和实际执行的不一样。
func visible(s string) string {
	var b strings.Builder
	for _, r := range strings.ReplaceAll(s, "\r\n", "\n") {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029') {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// question 是在智能体里请用户确认时显示的文字，一行一个参数。
func (t *tool) question(args json.RawMessage) string {
	e := t.explain(args)
	lines := []string{"允许执行 " + t.Name + "？"}
	if e.Title != "" {
		lines = append(lines, "操作："+e.Title)
	}
	if e.More != "" {
		lines = append(lines, "描述："+e.More)
	}
	for _, a := range e.Args {
		if a.Hint != "" {
			a.Label += "（" + a.Hint + "）"
		}
		if strings.Contains(a.Value, "\n") { // 写成一行，免得值里的换行看上去像另一个参数
			a.Value = visible(string(a.raw))
		}
		lines = append(lines, a.Label+"："+a.Value)
	}
	return strings.Join(lines, "\n")
}
