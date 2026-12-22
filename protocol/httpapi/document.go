package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"time"

	"go.yaml.in/yaml/v3"
)

// parse 解析接口定义，JSON 和 YAML 都行。
func parse(raw []byte) (document, error) {
	raw = bytes.TrimPrefix(raw, []byte("\ufeff"))
	var doc document
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if err := d.Decode(&doc); err != nil {
			if bad := (*json.SyntaxError)(nil); errors.As(err, &bad) {
				return nil, fmt.Errorf("JSON 格式错误，请检查第%d行", 1+bytes.Count(raw[:min(bad.Offset, int64(len(raw)))], []byte("\n")))
			}
			return nil, errors.New("JSON 内容不完整")
		}
		return doc, nil
	}
	var v any
	if err := yaml.Unmarshal(raw, &v); err != nil {
		if at := yamlLine.FindStringSubmatch(err.Error()); at != nil {
			return nil, fmt.Errorf("YAML 格式错误，请检查第%s行", at[1])
		}
		return nil, errors.New("YAML 格式错误")
	}
	m, ok := plain(v).(map[string]any)
	if !ok {
		return nil, errors.New("内容不是有效的接口定义")
	}
	return m, nil
}

// yamlLine 从 YAML 库的报错里取出行号。
var yamlLine = regexp.MustCompile(`line (\d+)`)

// plain 把 YAML 特有的类型换成 JSON 有的类型。例如没加引号的 200: 会被当成数字键，日期会被当成时间。
func plain(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, child := range v {
			v[k] = plain(child)
		}
		return v
	case map[any]any:
		out := map[string]any{}
		for k, child := range v {
			out[fmt.Sprint(plain(k))] = plain(child)
		}
		return out
	case []any:
		for i, child := range v {
			v[i] = plain(child)
		}
		return v
	case time.Time:
		if v.Equal(v.Truncate(24 * time.Hour)) {
			return v.Format(time.DateOnly)
		}
		return v.Format(time.RFC3339)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Sprint(v)
		}
	}
	return v
}

// fromSwagger 把 Swagger 2.0 文档就地改写成 OpenAPI 3.0 的样子，后面的代码就不用区分了。
func fromSwagger(doc document) {
	if host := text(doc["host"]); host != "" {
		scheme := "https"
		if list, _ := doc["schemes"].([]any); len(list) > 0 && !slices.Contains(list, any("https")) {
			scheme = text(list[0])
		}
		doc["servers"] = []any{map[string]any{"url": scheme + "://" + host + text(doc["basePath"])}}
	} else if base := text(doc["basePath"]); base != "" {
		doc["servers"] = []any{map[string]any{"url": base}}
	}
	schemes, _ := doc["securityDefinitions"].(map[string]any)
	for _, s := range schemes {
		if m, _ := s.(map[string]any); m["type"] == "basic" {
			m["type"], m["scheme"] = "http", "basic"
		}
	}
	doc["components"] = map[string]any{"securitySchemes": schemes}

	paths, _ := doc["paths"].(map[string]any)
	for path, raw := range paths {
		item, err := doc.deref(raw)
		if err != nil {
			continue
		}
		item = maps.Clone(item)
		common, _ := item["parameters"].([]any)
		delete(item, "parameters")
		for _, method := range methods {
			if op, ok := item[method].(map[string]any); ok {
				item[method] = doc.fromSwaggerOp(op, common)
			}
		}
		paths[path] = item
	}
}

func (d document) fromSwaggerOp(op map[string]any, common []any) map[string]any {
	op = maps.Clone(op)
	consumes, _ := op["consumes"].([]any)
	if consumes == nil {
		consumes, _ = d["consumes"].([]any)
	}
	own, _ := op["parameters"].([]any)
	form, required, params := map[string]any{}, []any{}, []any{}
	byKey := map[[2]string]int{}
	for _, raw := range slices.Concat(common, own) {
		p, err := d.deref(raw)
		if err != nil {
			params = append(params, raw) // 留给后面报错
			continue
		}
		switch text(p["in"]) {
		case "body":
			kind := "application/json"
			if len(consumes) > 0 && !slices.ContainsFunc(consumes, func(c any) bool { return jsonType(map[string]any{text(c): true}) != "" }) {
				kind = text(consumes[0])
			}
			op["requestBody"] = map[string]any{
				"required": p["required"], "description": p["description"],
				"content": map[string]any{kind: map[string]any{"schema": p["schema"]}},
			}
		case "formData":
			form[text(p["name"])] = describe(simpleSchema(p), text(p["description"]))
			if p["required"] == true {
				required = append(required, p["name"])
			}
		default:
			n := map[string]any{"name": p["name"], "in": p["in"], "required": p["required"], "description": p["description"], "schema": simpleSchema(p)}
			switch f := text(p["collectionFormat"]); f {
			case "", "csv":
				n["explode"] = false
			case "multi":
			default:
				n["style"] = f
			}
			key := [2]string{text(p["in"]), text(p["name"])}
			if i, dup := byKey[key]; dup {
				params[i] = n
				continue
			}
			byKey[key] = len(params)
			params = append(params, n)
		}
	}
	if len(form) > 0 {
		kind := formURL
		if slices.Contains(consumes, any(formMultipart)) && !slices.Contains(consumes, any(formURL)) {
			kind = formMultipart
		}
		op["requestBody"] = map[string]any{"required": len(required) > 0, "content": map[string]any{kind: map[string]any{
			"schema": map[string]any{"type": "object", "properties": form, "required": required},
		}}}
	}
	op["parameters"] = params

	responses, _ := op["responses"].(map[string]any)
	next := map[string]any{}
	for code, raw := range responses {
		if r, err := d.deref(raw); err == nil && r["schema"] != nil {
			next[code] = map[string]any{"content": map[string]any{"application/json": map[string]any{"schema": r["schema"]}}}
		}
	}
	op["responses"] = next
	return op
}

// simpleSchema 从参数里挑出描述类型的字段。Swagger 2.0 把它们直接写在参数上。
func simpleSchema(p map[string]any) map[string]any {
	s := map[string]any{}
	for _, k := range []string{
		"type", "format", "items", "enum", "default", "pattern", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum",
		"minLength", "maxLength", "minItems", "maxItems", "uniqueItems", "multipleOf",
	} {
		if v, ok := p[k]; ok {
			s[k] = v
		}
	}
	return s
}
