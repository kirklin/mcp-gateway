package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
)

// fieldsArg 是网关给每个工具加的参数，用来只取需要的字段。
const fieldsArg = "_fields"

// schema 是参数定义里的一段。root 是整份定义，引用要到那里去找。
type schema struct{ root, node map[string]any }

func parseSchema(raw json.RawMessage) (schema, error) {
	var root map[string]any
	if err := decode(raw, &root); err != nil {
		return schema{}, failf(codeGateway, "工具的参数格式错误：%v", err)
	}
	return schema{root, root}, nil
}

// decode 保留数字的原文，超过 2^53 的整数才不会变。
func decode(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.More() {
		return fmt.Errorf("多余的内容")
	}
	return nil
}

func (s schema) at(v any) schema {
	m, _ := v.(map[string]any)
	for range 8 { // 引用可能指回自己
		ref, _ := m["$ref"].(string)
		path, ok := strings.CutPrefix(ref, "#/")
		if !ok {
			break
		}
		var target any = s.root
		for key := range strings.SplitSeq(path, "/") {
			in, _ := target.(map[string]any)
			target = in[strings.NewReplacer("~1", "/", "~0", "~").Replace(key)]
		}
		found, _ := target.(map[string]any)
		own := maps.Clone(m)
		delete(own, "$ref")
		m = maps.Clone(found)
		if m == nil {
			m = map[string]any{}
		}
		maps.Copy(m, own) // 字段自己写了说明的，以自己的为准
	}
	return schema{s.root, m}
}

// parts 是组合在一起的几种写法。
func (s schema) parts() (out []schema) {
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		list, _ := s.node[key].([]any)
		for _, v := range list {
			out = append(out, s.at(v))
		}
	}
	return out
}

func (s schema) prop(name string) (schema, bool) { return s.lookup(name, 5) }

func (s schema) lookup(name string, depth int) (schema, bool) {
	props, _ := s.node["properties"].(map[string]any)
	if v, ok := props[name]; ok {
		return s.at(v), true
	}
	for _, p := range s.parts() {
		if depth > 0 {
			if v, ok := p.lookup(name, depth-1); ok {
				return v, true
			}
		}
	}
	return schema{}, false
}

// types 列出能接受的类型。空的表示没写，什么都行。
func (s schema) types() []string { return s.typesIn(5) }

func (s schema) typesIn(depth int) (out []string) {
	switch t := s.node["type"].(type) {
	case string:
		return []string{t}
	case []any:
		for _, v := range t {
			out = append(out, fmt.Sprint(v))
		}
		return out
	}
	values, _ := s.node["enum"].([]any)
	if v, ok := s.node["const"]; ok {
		values = append(values, v)
	}
	for _, v := range values {
		switch v.(type) {
		case string:
			out = append(out, "string")
		case json.Number:
			out = append(out, "number")
		case bool:
			out = append(out, "boolean")
		}
	}
	if s.node["properties"] != nil {
		out = append(out, "object")
	}
	if s.node["items"] != nil {
		out = append(out, "array")
	}
	for _, p := range s.parts() {
		if depth > 0 {
			out = append(out, p.typesIn(depth-1)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// props 是对象里的字段名，按字母排序。
func (s schema) props(depth int) (names []string) {
	own, _ := s.node["properties"].(map[string]any)
	names = slices.Collect(maps.Keys(own))
	for _, p := range s.parts() {
		if depth > 0 {
			names = append(names, p.props(depth-1)...)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (s schema) needs(name string) bool {
	list, _ := s.node["required"].([]any)
	if slices.Contains(list, any(name)) {
		return true
	}
	all, _ := s.node["allOf"].([]any)
	return slices.ContainsFunc(all, func(v any) bool { return s.at(v).needs(name) })
}

// param 是一个可以写成 名称=值 的参数。
type param struct {
	name     string
	kind     string
	required bool   // 一定要填
	with     string // 填了它就要填这个参数
	note     string
}

func (p param) String() string {
	need := "选填"
	if p.required {
		need = "必填"
	} else if p.with != "" {
		need = "填写 " + p.with + " 时必填"
	}
	return fmt.Sprintf("%s：%s，%s%s", p.name, p.kind, need, after("。", p.note))
}

// params 列出全部参数，对象拆成一个个字段，名称可以直接用在命令里。
func (s schema) params() (out []param) {
	var add func(s schema, prefix string, required bool, depth int)
	add = func(s schema, prefix string, required bool, depth int) {
		for _, name := range s.props(5) {
			if prefix == "" && name == fieldsArg {
				continue
			}
			p, _ := s.prop(name)
			full, need := prefix+name, s.needs(name)
			if depth > 0 && len(p.props(5)) > 0 {
				add(p, full+".", required && need, depth-1)
				continue
			}
			out = append(out, param{name: full, kind: p.kind(3), required: required && need, note: p.note()})
			if need && !required {
				out[len(out)-1].with = strings.TrimSuffix(prefix, ".")
			}
		}
	}
	add(s, "", true, 4)
	slices.SortStableFunc(out, func(a, b param) int { // 必填的在前面
		switch {
		case a.required == b.required:
			return 0
		case a.required:
			return -1
		}
		return 1
	})
	return out
}

// kind 用一行写出类型，写法和 TypeScript 相近，模型和人都看得懂。
func (s schema) kind(depth int) string {
	if v, ok := s.node["const"]; ok {
		return encode(v)
	}
	if list, _ := s.node["enum"].([]any); len(list) > 0 {
		var out []string
		for _, v := range list {
			out = append(out, encode(v))
		}
		return strings.Join(out, " | ")
	}
	var out []string
	for _, t := range s.types() {
		switch t {
		case "array":
			item := s.at(s.node["items"]).kind(depth - 1)
			if strings.Contains(item, " | ") && !strings.HasPrefix(item, "{") {
				item = "(" + item + ")"
			}
			t = item + "[]"
		case "object":
			if names := s.props(5); len(names) > 0 && depth > 0 {
				var fields []string
				for _, name := range names {
					p, _ := s.prop(name)
					if !s.needs(name) {
						name += "?"
					}
					fields = append(fields, name+": "+p.kind(depth-1))
				}
				t = "{" + strings.Join(fields, ", ") + "}"
			}
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return "any"
	}
	return strings.Join(out, " | ")
}

func (s schema) note() string {
	desc, _ := s.node["description"].(string)
	if desc == "" {
		desc, _ = s.node["title"].(string)
	}
	parts := []string{strings.TrimSuffix(strings.Join(strings.Fields(desc), " "), "。")}
	for _, k := range [][2]string{{"default", "默认为"}, {"minimum", "最小"}, {"maximum", "最大"}, {"format", "格式为 "}} {
		if v, ok := s.node[k[0]]; ok && v != nil {
			text, plain := v.(string)
			if !plain {
				text = encode(v)
			}
			if !strings.Contains(desc, text) { // 说明里多半已经写了
				parts = append(parts, k[1]+text)
			}
		}
	}
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "，")
}

// fields 是返回内容里可以选的字段，网关写在 _fields 的说明里。
func (s schema) fields() string {
	p, _ := s.prop(fieldsArg)
	desc, _ := p.node["description"].(string)
	_, known, _ := strings.Cut(desc, "可用字段：")
	return strings.TrimSuffix(known, "。")
}

// assign 把一个 名称=值 写进参数。点号表示嵌套。
func (s schema) assign(args map[string]any, name, value string) error {
	return s.put(args, name, name, value)
}

func (s schema) put(args map[string]any, full, name, value string) error {
	p, ok := s.prop(name)
	if head, rest, nested := strings.Cut(name, "."); !ok && nested {
		if child, ok := s.prop(head); ok && slices.Contains(child.types(), "object") {
			in, _ := args[head].(map[string]any)
			if in == nil {
				in = map[string]any{}
				args[head] = in
			}
			return child.put(in, full, rest, value)
		}
	}
	if extra, open := s.node["additionalProperties"]; !ok && (!open || extra == false) { // 多半是写错了。不拦下来的话，有的服务会直接忽略
		return failf(codeUsage, "没有 %s 参数，可使用 mgw show 查看全部参数", full)
	} else if !ok {
		p = s.at(extra)
	}
	v, err := p.convert(value)
	if err != nil {
		return failf(codeUsage, "参数 %s %v", full, err)
	}
	old, repeated := args[name].([]any)
	if more, ok := v.([]any); ok && repeated { // 数组可以重复写几次
		v = append(old, more...)
	}
	args[name] = v
	return nil
}

// missing 列出必填但没填的参数。
func (s schema) missing(args map[string]any, prefix string) (out []string) {
	for _, name := range s.props(5) {
		p, _ := s.prop(name)
		v, given := args[name]
		in, object := v.(map[string]any)
		if !given && !s.needs(name) || given && !object {
			continue
		}
		var lack []string
		if strings.Count(prefix, ".") < 5 { // 定义可能引用自己
			lack = p.missing(in, prefix+name+".")
		}
		if !given && len(lack) == 0 {
			lack = []string{prefix + name}
		}
		out = append(out, lack...)
	}
	return out
}

var kinds = map[string]string{"integer": "整数", "number": "数字", "boolean": " true 或 false", "array": "数组", "object": " JSON 对象", "null": " null"}

// convert 按参数的类型转换文字。能当成别的类型时，不当成字符串。
func (s schema) convert(text string) (any, error) {
	types := s.types()
	if len(types) == 0 {
		var v any
		if decode([]byte(text), &v) == nil {
			return v, nil
		}
		return text, nil
	}
	var want []string
	for _, t := range types {
		var v any
		valid := decode([]byte(text), &v) == nil
		switch t {
		case "integer":
			if _, ok := new(big.Int).SetString(text, 10); ok && valid {
				return json.Number(text), nil
			}
		case "number":
			if n, ok := v.(json.Number); ok && valid {
				return n, nil
			}
		case "boolean":
			if b, ok := v.(bool); ok && valid {
				return b, nil
			}
		case "null":
			if text == "null" {
				return nil, nil
			}
		case "object":
			if m, ok := v.(map[string]any); ok && valid {
				return m, nil
			}
		case "array":
			if list, ok := v.([]any); ok && valid {
				return list, nil
			}
			if len(types) > 1 { // 还能是别的类型，不能随便拆
				break
			}
			out := []any{}
			if text == "" {
				return out, nil
			}
			for part := range strings.SplitSeq(text, ",") {
				item, err := s.at(s.node["items"]).convert(strings.TrimSpace(part))
				if err != nil {
					return nil, fmt.Errorf("中的%q %w", part, err)
				}
				out = append(out, item)
			}
			return out, nil
		}
		want = append(want, kinds[t])
	}
	if slices.Contains(types, "string") {
		return text, nil
	}
	return nil, fmt.Errorf("需为%s", strings.ReplaceAll(strings.Join(want, "、"), "、 ", "、"))
}

// encode 写成 JSON，不转义 < > &。
func encode(v any) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if e.Encode(v) != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSpace(b.String())
}
