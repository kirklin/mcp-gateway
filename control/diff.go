package control

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// param 是一个参数在对比时要看的东西。
type param struct {
	kind     string // 类型，给人看的
	required bool
	rest     string // 其余约束，只看变没变
	desc     string
}

// flatten 把 schema 摊平成 路径 → 参数。
func flatten(schema json.RawMessage) map[string]param {
	var root map[string]any
	json.Unmarshal(schema, &root)
	defs, _ := root["$defs"].(map[string]any)
	out := map[string]param{}
	var walk func(prefix string, m map[string]any, seen []string)
	walk = func(prefix string, m map[string]any, seen []string) {
		if ref, ok := m["$ref"].(string); ok {
			name := strings.TrimPrefix(ref, "#/$defs/")
			target, _ := defs[name].(map[string]any)
			if slices.Contains(seen, name) || len(seen) > 5 { // 自己引用自己的结构，到此为止
				return
			}
			walk(prefix, target, append(slices.Clone(seen), name))
			return
		}
		required, _ := m["required"].([]any)
		props, _ := m["properties"].(map[string]any)
		for name, v := range props {
			p, _ := v.(map[string]any)
			path := prefix + name
			rest := map[string]any{}
			for k, v := range p {
				if !slices.Contains([]string{"properties", "items", "required", "description", "title", "examples"}, k) {
					rest[k] = v
				}
			}
			raw, _ := json.Marshal(rest)
			desc, _ := p["description"].(string)
			out[path] = param{kindOf(p, defs), slices.Contains(required, any(name)), string(raw), desc}
			walk(path+".", p, seen)
			if items, ok := p["items"].(map[string]any); ok {
				walk(path+"[].", items, seen)
			}
		}
	}
	walk("", root, nil)
	return out
}

func kindOf(p, defs map[string]any) string {
	if ref, ok := p["$ref"].(string); ok {
		if d, ok := defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any); ok {
			return kindOf(d, nil)
		}
	}
	switch t := p["type"].(type) {
	case string:
		if t == "array" {
			items, _ := p["items"].(map[string]any)
			return kindOf(items, defs) + "[]"
		}
		return t
	case []any:
		var names []string
		for _, n := range t {
			names = append(names, fmt.Sprint(n))
		}
		return strings.Join(names, "|")
	}
	return "any"
}

// schemaChanges 用人话说明参数有什么变化。会让现有用法出错的排在前面。
func schemaChanges(old, now json.RawMessage) []string {
	a, b := flatten(old), flatten(now)
	var breaking, other []string
	for _, k := range slices.Sorted(maps.Keys(a)) {
		if _, ok := b[k]; !ok {
			breaking = append(breaking, "移除参数 "+k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(b)) {
		p := b[k]
		was, ok := a[k]
		switch {
		case !ok && p.required:
			breaking = append(breaking, fmt.Sprintf("新增必填参数 %s（%s）", k, p.kind))
		case !ok:
			other = append(other, fmt.Sprintf("新增参数 %s（%s）", k, p.kind))
		case was.kind != p.kind:
			breaking = append(breaking, fmt.Sprintf("参数 %s 的类型由 %s 改为 %s", k, was.kind, p.kind))
		case !was.required && p.required:
			breaking = append(breaking, "参数 "+k+" 改为必填")
		case was.required && !p.required:
			other = append(other, "参数 "+k+" 改为选填")
		case was.rest != p.rest:
			other = append(other, "参数 "+k+" 的取值范围已变更")
		case was.desc != p.desc:
			other = append(other, "参数 "+k+" 的描述已变更")
		}
	}
	return append(breaking, other...)
}

func fieldChanges(old, now []string) []string {
	var out []string
	gone := slices.DeleteFunc(slices.Clone(old), func(f string) bool { return slices.Contains(now, f) })
	added := slices.DeleteFunc(slices.Clone(now), func(f string) bool { return slices.Contains(old, f) })
	if len(gone) > 0 {
		out = append(out, "移除响应字段 "+strings.Join(gone, "、"))
	}
	if len(added) > 0 {
		out = append(out, "新增响应字段 "+strings.Join(added, "、"))
	}
	return out
}

func rw(write bool) string {
	if write {
		return "写操作"
	}
	return "只读"
}

// revisionChanges 说明一个版本比另一个版本改了什么。
func revisionChanges(old, now *Revision) []string {
	out := []string{}
	if old.Write != now.Write {
		out = append(out, "类型由「"+rw(old.Write)+"」改为「"+rw(now.Write)+"」")
	}
	if old.Host != now.Host {
		out = append(out, "目标主机由 "+old.Host+" 改为 "+now.Host)
	}
	out = append(out, schemaChanges(old.InputSchema, now.InputSchema)...)
	out = append(out, fieldChanges(old.Fields, now.Fields)...)
	if old.Description != now.Description {
		out = append(out, "描述已变更")
	}
	if old.SourceText != now.SourceText && now.Description != now.SourceText {
		out = append(out, "接口定义中的描述已更新，当前仍使用手动填写的描述，请核对")
	}
	if len(out) == 0 && string(old.Binding) != string(now.Binding) {
		out = append(out, "调用方式已变更，参数和响应不变")
	}
	return out
}
