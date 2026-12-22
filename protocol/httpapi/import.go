// Package httpapi 把 OpenAPI 3.x 和 Swagger 2.0 描述的 HTTP 接口变成工具。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"mcp-gateway/gateway"
)

type api struct{ client *http.Client }

// New 用 client 去读接口定义、调接口。
func New(client *http.Client) gateway.Protocol { return &api{client} }

// binding 记录每个参数该放到请求的哪个位置。
type binding struct {
	Method   string   `json:"method"`
	Base     string   `json:"base"`
	Path     string   `json:"path"` // 路径模板，例如 /users/{id}
	Params   []param  `json:"params,omitempty"`
	BodyType string   `json:"bodyType,omitempty"` // 请求体的 Content-Type。内容取自参数 body
	Deep     []string `json:"deep,omitempty"`     // 表单里要展开成 a[b]=1 的字段
}

type param struct {
	Arg   string `json:"arg"`             // 工具里的参数名
	Name  string `json:"name"`            // 接口里的原名
	In    string `json:"in"`              // path、query 或 header
	Style string `json:"style,omitempty"` // 数组和对象怎么写，见下面的常量
}

const (
	styleRepeat = ""       // 数组：a=1&a=2
	styleComma  = "comma"  // 数组：a=1,2
	styleDeep   = "deep"   // 对象：a[x]=1&a[y]=2
	styleSpread = "spread" // 对象：x=1&y=2
	styleJSON   = "json"   // 整个写成 JSON
)

var methods = []string{"get", "head", "post", "put", "patch", "delete"}

func (a *api) Import(ctx context.Context, src gateway.Source) (gateway.Catalog, error) {
	doc, err := a.fetch(ctx, src)
	if err != nil {
		return gateway.Catalog{}, err
	}
	version := text(doc["openapi"])
	if text(doc["swagger"]) == "2.0" {
		fromSwagger(doc)
		version = "3.0"
	}
	if !strings.HasPrefix(version, "3.") {
		return gateway.Catalog{}, errors.New("仅支持 OpenAPI 3.x 和 Swagger 2.0")
	}
	base := strings.TrimRight(src.Options["baseURL"], "/")
	if base == "" {
		// 不直接用文档里的地址：文档被人改了，网关就会把凭证发到别处去。
		return gateway.Catalog{}, &gateway.NeedsOption{Name: "baseURL", Suggest: doc.servers(src.URL)}
	}
	u, err := baseURL(base)
	if err != nil {
		return gateway.Catalog{}, err
	}

	im := importer{doc: doc, base: base, host: u.Host, old: strings.HasPrefix(version, "3.0"), name: gateway.Namer()}
	out := gateway.Catalog{Auth: doc.auth()}
	paths, _ := doc["paths"].(map[string]any)
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		item, err := doc.deref(paths[path])
		if err != nil {
			out.Skipped = append(out.Skipped, path+"："+err.Error())
			continue
		}
		for _, method := range methods {
			op, ok := item[method].(map[string]any)
			if !ok {
				continue
			}
			label := strings.ToUpper(method) + " " + path + "："
			t, notes, err := im.tool(path, method, item, op)
			if err != nil {
				out.Skipped = append(out.Skipped, label+err.Error())
				continue
			}
			out.Tools = append(out.Tools, t)
			for _, n := range notes {
				out.Skipped = append(out.Skipped, label+n)
			}
		}
	}
	return out, nil
}

func (a *api) fetch(ctx context.Context, src gateway.Source) (document, error) {
	if len(src.Document) > 0 {
		return parse(src.Document)
	}
	raw, err := gateway.Fetch(ctx, a.client, src.URL, src.Credential, "application/json, application/yaml, */*;q=0.8")
	if err != nil {
		return nil, err
	}
	return parse(raw)
}

// baseURL 检查接口地址。
func baseURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" || u.RawQuery != "" {
		return nil, fmt.Errorf("接口地址%q无效，正确的格式为 https://api.example.com/v1", s)
	}
	return u, nil
}

type importer struct {
	doc  document
	base string
	host string
	old  bool // OpenAPI 3.0
	name func(string) string
}

func (im *importer) tool(path, method string, item, op map[string]any) (t gateway.Tool, notes []string, err error) {
	if op["deprecated"] == true {
		return t, nil, errors.New("接口已废弃")
	}
	b := binding{Method: strings.ToUpper(method), Base: im.base, Path: path}
	sch := &schemas{doc: im.doc, old: im.old, defs: map[string]any{}, names: map[string]string{}, name: gateway.Namer()}
	props, required, arg := map[string]any{}, []string{}, gateway.Namer()

	if op["requestBody"] != nil {
		body, err := im.doc.deref(op["requestBody"])
		if err != nil {
			return t, nil, err
		}
		content, _ := body["content"].(map[string]any)
		if b.BodyType = bodyType(content); b.BodyType == "" {
			return t, nil, fmt.Errorf("暂不支持请求格式 %s", strings.Join(slices.Sorted(maps.Keys(content)), "、"))
		}
		media, _ := content[b.BodyType].(map[string]any)
		from := media["schema"]
		if isForm(b.BodyType) {
			form, dropped, err := im.form(from)
			if err != nil {
				return t, nil, err
			}
			from, notes, b.Deep = form, append(notes, dropped...), deepFields(media)
		}
		schema, err := sch.convert(from)
		if err != nil {
			return t, nil, err
		}
		name := arg("body")
		props[name] = describe(schema, text(body["description"]))
		if body["required"] == true {
			required = append(required, name)
		}
	}

	params, err := im.params(item, op)
	if err != nil {
		return t, nil, err
	}
	for _, p := range params {
		name, in := text(p["name"]), text(p["in"])
		must := p["required"] == true || in == "path"
		if why := im.unsupported(p); why != "" {
			if must {
				return t, nil, fmt.Errorf("必填参数 %s %s", name, why)
			}
			notes = append(notes, fmt.Sprintf("已忽略可选参数 %s，该参数%s", name, why))
			continue
		}
		from, style := im.shape(p)
		schema, err := sch.convert(from)
		if err != nil {
			return t, nil, err
		}
		a := arg(name)
		props[a] = describe(schema, text(p["description"]))
		if must {
			required = append(required, a)
		}
		b.Params = append(b.Params, param{Arg: a, Name: name, In: in, Style: style})
	}

	root := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		root["required"] = required
	}
	if len(sch.defs) > 0 {
		root["$defs"] = sch.defs
	}
	name := text(op["operationId"])
	if name == "" {
		name = method + "_" + path
	}
	t = gateway.Tool{
		Name:        im.name(name),
		Description: introduce(op),
		Write:       method != "get" && method != "head",
		Key:         b.Method + " " + path,
		Host:        im.host,
		Fields:      im.fields(op),
	}
	if t.InputSchema, err = json.Marshal(root); err != nil {
		return t, nil, err
	}
	t.Binding, err = json.Marshal(b)
	return t, notes, err
}

// params 合并写在路径上的公共参数和接口自己的参数，同名同位置的以接口自己的为准。
func (im *importer) params(item, op map[string]any) ([]map[string]any, error) {
	var out []map[string]any
	at := map[[2]string]int{}
	for _, group := range []any{item["parameters"], op["parameters"]} {
		list, _ := group.([]any)
		for _, raw := range list {
			p, err := im.doc.deref(raw)
			if err != nil {
				return nil, err
			}
			key := [2]string{text(p["in"]), text(p["name"])}
			if i, ok := at[key]; ok {
				out[i] = p
				continue
			}
			at[key] = len(out)
			out = append(out, p)
		}
	}
	return out, nil
}

// reserved 是由网关或 HTTP 协议自己负责的请求头，不能让模型填。
var reserved = []string{
	"accept", "authorization", "connection", "content-length", "content-type", "cookie", "host",
	"proxy-authorization", "traceparent", "transfer-encoding", "user-agent",
}

func (im *importer) unsupported(p map[string]any) string {
	in, style := text(p["in"]), text(p["style"])
	normal, known := map[string]string{"path": "simple", "query": "form", "header": "simple"}[in]
	from, how := im.shape(p)
	switch {
	case !known:
		return "位于 " + in + " 中，暂不支持"
	case in == "header" && slices.Contains(reserved, strings.ToLower(text(p["name"]))):
		return "由网关填写"
	case from == nil:
		return "缺少 schema，暂不支持"
	case how == styleJSON || how == styleDeep && in == "query":
		return ""
	case style != "" && style != normal:
		return "使用 style=" + style + "，暂不支持"
	case im.isObject(from) && how != styleSpread:
		return "类型为 object，暂不支持"
	}
	return ""
}

// shape 取出参数的 schema，并决定数组和对象怎么写进请求。
func (im *importer) shape(p map[string]any) (schema any, style string) {
	if schema = p["schema"]; schema == nil {
		content, _ := p["content"].(map[string]any)
		if media, ok := content[jsonType(content)].(map[string]any); ok {
			return media["schema"], styleJSON
		}
		return nil, ""
	}
	switch {
	case text(p["style"]) == "deepObject":
		return schema, styleDeep
	case text(p["in"]) != "query" || p["explode"] == false:
		return schema, styleComma
	case im.isObject(schema):
		return schema, styleSpread
	}
	return schema, styleRepeat
}

func (im *importer) isObject(schema any) bool {
	s, err := im.doc.deref(schema)
	return err == nil && (hasType(s, "object") || s["properties"] != nil)
}

func hasType(s map[string]any, want string) bool {
	list, _ := s["type"].([]any)
	return s["type"] == want || slices.Contains(list, any(want))
}

func isForm(contentType string) bool { return contentType == formURL || contentType == formMultipart }

const (
	formURL       = "application/x-www-form-urlencoded"
	formMultipart = "multipart/form-data"
)

// bodyType 从接口接受的几种请求体里挑一种，优先用 JSON。
func bodyType(content map[string]any) string {
	if t := jsonType(content); t != "" {
		return t
	}
	for _, t := range []string{formURL, formMultipart} {
		if content[t] != nil {
			return t
		}
	}
	return ""
}

// form 去掉表单里的文件字段。模型给不出文件内容，必填的话整个接口就用不了。
func (im *importer) form(schema any) (out map[string]any, notes []string, err error) {
	s, err := im.doc.deref(schema)
	if err != nil {
		return nil, nil, err
	}
	out = maps.Clone(s)
	from, _ := s["properties"].(map[string]any)
	props := map[string]any{}
	required, _ := s["required"].([]any)
	for name, v := range from {
		p, err := im.doc.deref(v)
		if err != nil {
			return nil, nil, err
		}
		items, _ := im.doc.deref(p["items"])
		if p["format"] == "binary" || p["type"] == "file" || p["contentMediaType"] != nil || items["format"] == "binary" {
			if slices.Contains(required, any(name)) {
				return nil, nil, fmt.Errorf("暂不支持上传文件 %s", name)
			}
			notes = append(notes, "已忽略可选的文件字段 "+name)
			continue
		}
		props[name] = v
	}
	out["properties"] = props
	return out, notes, nil
}

// deepFields 找出表单里要写成 a[b]=1 的字段，Stripe 这类接口会这样要求。
func deepFields(media map[string]any) []string {
	var out []string
	encoding, _ := media["encoding"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(encoding)) {
		if e, _ := encoding[name].(map[string]any); e["style"] == "deepObject" {
			out = append(out, name)
		}
	}
	return out
}

// fields 列出成功时返回哪些字段，由浅到深，最多 40 个。
func (im *importer) fields(op map[string]any) []string {
	responses, _ := op["responses"].(map[string]any)
	for _, code := range []string{"200", "201", "202", "203", "2XX", "default"} {
		res, err := im.doc.deref(responses[code])
		if err != nil {
			continue
		}
		content, _ := res["content"].(map[string]any)
		if media, ok := content[jsonType(content)].(map[string]any); ok {
			return im.doc.fieldPaths(media["schema"])
		}
	}
	return nil
}

func (d document) fieldPaths(schema any) []string {
	type at struct {
		prefix string
		schema any
		depth  int
	}
	var out []string
	for queue := []at{{schema: schema}}; len(queue) > 0; queue = queue[1:] {
		here := queue[0]
		s, err := d.deref(here.schema)
		if err != nil {
			continue
		}
		for _, k := range []string{"allOf", "anyOf", "oneOf"} {
			list, _ := s[k].([]any)
			for _, sub := range list {
				if here.depth < 8 { // 定义可能绕圈
					queue = append(queue, at{here.prefix, sub, here.depth + 1})
				}
			}
		}
		if s["items"] != nil && here.depth < 8 {
			queue = append(queue, at{here.prefix, s["items"], here.depth + 1})
		}
		props, _ := s["properties"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(props)) {
			path := here.prefix + name
			if strings.Contains(name, ".") || slices.Contains(out, path) {
				continue
			}
			if out = append(out, path); len(out) == 40 {
				return out
			}
			if strings.Count(path, ".") < 2 {
				queue = append(queue, at{path + ".", props[name], here.depth + 1})
			}
		}
	}
	return out
}

func jsonType(content map[string]any) string {
	keys := slices.Sorted(maps.Keys(content))
	for _, k := range keys {
		if k == "application/json" || strings.HasPrefix(k, "application/json;") {
			return k
		}
	}
	for _, k := range keys {
		if strings.HasSuffix(k, "+json") {
			return k
		}
	}
	return ""
}

// describe 给 schema 加上说明。
func describe(schema any, desc string) any {
	m, ok := schema.(map[string]any)
	if !ok {
		m = map[string]any{}
	}
	if desc = strings.TrimSpace(desc); desc != "" {
		m["description"] = desc
	}
	return m
}

func text(v any) string { s, _ := v.(string); return s }

type document map[string]any

// servers 列出文档里写的接口地址。相对地址按文档自己的地址补全。
func (d document) servers(from string) []string {
	base, _ := url.Parse(from)
	out := []string{}
	list, _ := d["servers"].([]any)
	for _, s := range list {
		m, _ := s.(map[string]any)
		u, err := url.Parse(text(m["url"]))
		if err != nil || text(m["url"]) == "" {
			continue
		}
		if base != nil && base.Host != "" {
			u = base.ResolveReference(u)
		}
		out = append(out, strings.TrimRight(u.String(), "/"))
	}
	return out
}

// auth 说明文档里写的认证方式。
func (d document) auth() []string {
	components, _ := d["components"].(map[string]any)
	schemes, _ := components["securitySchemes"].(map[string]any)
	var out []string
	for _, name := range slices.Sorted(maps.Keys(schemes)) {
		s, err := d.deref(schemes[name])
		if err != nil {
			continue
		}
		switch s["type"] {
		case "apiKey":
			where := map[string]string{"header": "请求头", "query": "查询参数", "cookie": "Cookie"}[text(s["in"])]
			out = append(out, fmt.Sprintf("%s：API Key（%s），名称为 %s", name, where, text(s["name"])))
		case "http":
			out = append(out, fmt.Sprintf("%s：API Key（请求头），格式为 Authorization: %s <token>", name, text(s["scheme"])))
		case "oauth2", "openIdConnect":
			out = append(out, name+"：OAuth 2.0")
		default:
			out = append(out, fmt.Sprintf("%s：%s", name, text(s["type"])))
		}
	}
	return out
}

// deref 顺着 $ref 找到真正的内容。
func (d document) deref(v any) (map[string]any, error) {
	for range 10 {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, errors.New("接口定义结构错误")
		}
		ref, ok := m["$ref"].(string)
		if !ok {
			return m, nil
		}
		var err error
		if v, err = d.lookup(ref); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("$ref 循环引用")
}

func (d document) lookup(ref string) (any, error) {
	pointer, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil, fmt.Errorf("暂不支持引用其他文件 %s", ref)
	}
	var v any = map[string]any(d)
	for part := range strings.SplitSeq(pointer, "/") {
		if s, err := url.PathUnescape(part); err == nil {
			part = s
		}
		part = strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
		switch at := v.(type) {
		case map[string]any:
			v, ok = at[part]
		case []any:
			i, err := strconv.Atoi(part)
			if ok = err == nil && i >= 0 && i < len(at); ok {
				v = at[i]
			}
		default:
			ok = false
		}
		if !ok {
			return nil, fmt.Errorf("引用的 %s 不存在", ref)
		}
	}
	return v, nil
}

// introduce 把接口的摘要和说明拼在一起。很多文档会在说明里把摘要再写一遍，那样就只留说明。
func introduce(op map[string]any) string {
	summary, more := text(op["summary"]), text(op["description"])
	if strings.Contains(more, summary) {
		return more
	}
	return strings.TrimSpace(summary + "\n" + more)
}
