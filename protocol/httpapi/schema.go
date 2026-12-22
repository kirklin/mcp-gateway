package httpapi

import (
	"slices"
	"strings"
)

// schemas 把接口定义里的 schema 搬进工具自己的 $defs，让每个工具的 schema 能单独使用。
type schemas struct {
	doc   document
	old   bool              // OpenAPI 3.0 有几个写法和 JSON Schema 2020-12 不同，要改
	defs  map[string]any    // 新名字 → schema
	names map[string]string // 原来的 $ref → 新名字
	name  func(string) string
}

func (s *schemas) convert(v any) (any, error) {
	in, ok := v.(map[string]any)
	if !ok {
		return v, nil // true 和 false 也是合法的 schema
	}
	out := map[string]any{}
	for k, v := range in {
		var err error
		switch k {
		case "xml", "externalDocs", "discriminator", "example":
			continue // 只对文档工具有用
		case "$ref":
			v, err = s.ref(text(v))
		case "properties", "patternProperties", "dependentSchemas", "$defs":
			group := map[string]any{}
			from, _ := v.(map[string]any)
			for name, child := range from {
				if group[name], err = s.convert(child); err != nil {
					break
				}
			}
			v = group
		case "allOf", "anyOf", "oneOf", "prefixItems":
			from, _ := v.([]any)
			list := make([]any, len(from))
			for i, child := range from {
				if list[i], err = s.convert(child); err != nil {
					break
				}
			}
			v = list
		case "items", "additionalProperties", "not", "if", "then", "else", "contains",
			"propertyNames", "unevaluatedItems", "unevaluatedProperties":
			v, err = s.convert(v)
		}
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	if s.old {
		upgrade(out)
	}
	return out, nil
}

func (s *schemas) ref(ref string) (string, error) {
	name, ok := s.names[ref]
	if !ok {
		target, err := s.doc.lookup(ref)
		if err != nil {
			return "", err
		}
		name = s.name(ref[strings.LastIndexByte(ref, '/')+1:])
		s.names[ref] = name // 先记下名字，遇到引用自己的 schema 才不会没完没了
		if s.defs[name], err = s.convert(target); err != nil {
			return "", err
		}
	}
	return "#/$defs/" + name, nil
}

// upgrade 把 OpenAPI 3.0 特有的写法改成 JSON Schema 2020-12。
func upgrade(s map[string]any) {
	for _, limit := range []string{"minimum", "maximum"} {
		exclusive := "exclusive" + strings.ToUpper(limit[:1]) + limit[1:]
		if on, ok := s[exclusive].(bool); ok {
			delete(s, exclusive)
			if on && s[limit] != nil {
				s[exclusive] = s[limit]
				delete(s, limit)
			}
		}
	}
	if t, ok := s["type"].(string); ok && (s["nullable"] == true || s["x-nullable"] == true) {
		s["type"] = []any{t, "null"}
		if enum, ok := s["enum"].([]any); ok && !slices.Contains(enum, nil) {
			s["enum"] = append(slices.Clone(enum), nil)
		}
	}
	delete(s, "nullable")
	delete(s, "x-nullable")
}
