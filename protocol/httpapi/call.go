package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"mcp-gateway/gateway"
)

const maxResponse = 10 << 20

var placeholder = regexp.MustCompile(`\{([^{}]+)\}`)

func (a *api) Compile(t gateway.Tool) (gateway.CallFunc, error) {
	var b binding
	if err := json.Unmarshal(t.Binding, &b); err != nil {
		return nil, err
	}
	if u, err := baseURL(b.Base); err != nil {
		return nil, err
	} else if t.Host != "" && t.Host != u.Host { // 凭证按 Host 放行，两者必须是同一台
		return nil, fmt.Errorf("接口地址 %s 与工具的目标主机 %s 不一致", b.Base, t.Host)
	}
	inPath := map[string]bool{}
	for _, p := range b.Params {
		if p.In == "path" {
			inPath[p.Name] = true
		}
	}
	for _, m := range placeholder.FindAllStringSubmatch(b.Path, -1) {
		if !inPath[m[1]] {
			return nil, fmt.Errorf("路径 %s 中的 %s 没有对应的参数", b.Path, m[1])
		}
	}
	return func(ctx context.Context, c gateway.Call) (gateway.Result, error) { return a.call(ctx, b, c) }, nil
}

func (a *api) call(ctx context.Context, b binding, c gateway.Call) (gateway.Result, error) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(c.Args, &args); err != nil {
		return gateway.Result{}, err
	}
	path, query, header := b.Path, url.Values{}, http.Header{}
	// 展开对象时，不许它冒用别的参数的名字，否则模型能借它盖掉固定参数。
	var clash string
	expand := func(name, value string) {
		if slices.ContainsFunc(b.Params, func(p param) bool { return p.In == "query" && p.Name == name }) {
			clash = name
		}
		query.Add(name, value)
	}
	for _, p := range b.Params {
		raw := args[p.Arg]
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		if p.Style == styleJSON {
			raw, _ = json.Marshal(string(raw)) // 整个当成一段文字
		} else if p.Style == styleDeep || p.Style == styleSpread {
			name := p.Name
			if p.Style == styleSpread {
				name = ""
			}
			if err := flatten(name, raw, expand); err != nil {
				return refuse(fmt.Sprintf("参数 %s %v", p.Arg, err)), nil
			}
			if clash != "" {
				return refuse(fmt.Sprintf("参数 %s 不能包含 %s，该名称已被其他参数使用", p.Arg, clash)), nil
			}
			continue
		}
		values, err := texts(raw, p.In)
		if err != nil {
			return refuse(fmt.Sprintf("参数 %s %v", p.Arg, err)), nil
		}
		switch {
		case p.In == "path":
			for i, v := range values {
				values[i] = url.PathEscape(v)
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", strings.Join(values, ","))
		case p.In == "header":
			header.Set(p.Name, strings.Join(values, ","))
		case p.Style == styleComma:
			query.Set(p.Name, strings.Join(values, ","))
		default:
			query[p.Name] = append(query[p.Name], values...)
		}
	}
	if placeholder.MatchString(path) || climbs(path) {
		return refuse("路径参数缺失或无效"), nil
	}

	var body io.Reader
	if raw := args["body"]; b.BodyType != "" && len(raw) > 0 {
		data, contentType, err := encodeBody(raw, b)
		if err != nil {
			return refuse("参数 body " + err.Error()), nil
		}
		body = bytes.NewReader(data)
		header.Set("Content-Type", contentType)
	}
	req, err := http.NewRequestWithContext(ctx, b.Method, b.Base+path, body)
	if err != nil {
		return gateway.Result{}, err
	}
	req.URL.RawQuery = query.Encode()
	req.Header = header
	gateway.Credential{Header: c.Header, Query: c.Query}.Apply(req) // 放在模型给的参数之后，凭证就不会被盖掉
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", gateway.ClientName)

	res, err := a.client.Do(req)
	if err != nil {
		if u := (*url.Error)(nil); errors.As(err, &u) {
			err = u.Err // 去掉完整的 URL，里面有参数
		}
		return gateway.Result{}, fmt.Errorf("%s %s：%w", b.Method, b.Path, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return gateway.Result{}, err
	}
	if len(data) > maxResponse {
		return gateway.Result{}, fmt.Errorf("响应超过%dMB", maxResponse>>20)
	}
	out, err := asJSON(data)
	if err != nil {
		return gateway.Result{}, err
	}
	switch code := res.StatusCode; {
	case code >= 200 && code < 300:
		if len(out) == 0 {
			out = json.RawMessage(fmt.Sprintf(`{"status":%d}`, code))
		}
		return gateway.Result{JSON: out}, nil
	case code >= 400 && code < 500 && code != 401 && code != 407 && code != 408:
		msg, err := json.Marshal(struct {
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body,omitempty"`
		}{code, out})
		return gateway.Result{JSON: msg, IsError: true}, err
	case code == 401: // 网关带去的凭证有问题，模型改参数也没用
		return gateway.Result{}, fmt.Errorf("%s %s 返回401：%w", b.Method, b.Path, gateway.ErrUnauthorized)
	default:
		return gateway.Result{}, fmt.Errorf("%s %s 返回%d", b.Method, b.Path, res.StatusCode)
	}
}

// encodeBody 按接口要的格式写请求体。
func encodeBody(raw json.RawMessage, b binding) (data []byte, contentType string, err error) {
	if !isForm(b.BodyType) {
		return raw, b.BodyType, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, "", errors.New("需为一组字段")
	}
	type pair struct{ name, value string }
	var pairs []pair
	add := func(name, value string) { pairs = append(pairs, pair{name, value}) }
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		v := fields[name]
		if string(v) == "null" {
			continue
		}
		if slices.Contains(b.Deep, name) {
			err = flatten(name, v, add)
		} else if values, e := texts(v, "form"); e == nil {
			for _, s := range values {
				add(name, s)
			}
		} else { // 对象没有规定写法时，按规范写成 JSON
			add(name, string(v))
		}
		if err != nil {
			return nil, "", err
		}
	}
	if b.BodyType == formURL {
		form := url.Values{}
		for _, p := range pairs {
			form.Add(p.name, p.value)
		}
		return []byte(form.Encode()), formURL, nil
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range pairs {
		if err := w.WriteField(p.name, p.value); err != nil {
			return nil, "", err
		}
	}
	return buf.Bytes(), w.FormDataContentType(), w.Close()
}

// flatten 把对象展开成一个个参数：name 不为空时写成 name[x]=1，为空时直接写 x=1。
func flatten(name string, raw json.RawMessage, add func(name, value string)) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return err
	}
	var walk func(name string, v any) error
	walk = func(name string, v any) error {
		switch v := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(v)) {
				next := name + "[" + k + "]"
				if name == "" {
					next = k
				}
				if err := walk(next, v[k]); err != nil {
					return err
				}
			}
			return nil
		case []any:
			for i, child := range v {
				if err := walk(fmt.Sprintf("%s[%d]", name, i), child); err != nil {
					return err
				}
			}
			return nil
		case nil:
			return nil
		}
		if name == "" {
			return errors.New("需为一组字段")
		}
		s, err := scalar(v)
		add(name, s)
		return err
	}
	return walk(name, v)
}

func scalar(v any) (string, error) {
	switch v := v.(type) {
	case string:
		return v, nil
	case json.Number:
		return v.String(), nil
	case bool:
		return strconv.FormatBool(v), nil
	}
	return "", errors.New("仅支持文字、数字、布尔值及其数组")
}

// texts 把参数值变成文字。数组有几个元素就有几段。
func texts(raw json.RawMessage, in string) ([]string, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	list, ok := v.([]any)
	if !ok {
		list = []any{v}
	}
	out := make([]string, len(list))
	for i, v := range list {
		var err error
		if out[i], err = scalar(v); err != nil {
			return nil, err
		}
		switch {
		case in == "path" && (out[i] == "" || climbs(strings.ReplaceAll(out[i], `\`, "/"))):
			return nil, errors.New("不能为空，且不能包含 . 或 .. 路径")
		case in == "header" && strings.ContainsFunc(out[i], unicode.IsControl):
			return nil, errors.New("不能包含换行等控制字符")
		}
	}
	return out, nil
}

// climbs 报告路径里有没有 . 或 ..。有的后端会先解码再找路由，
// 模型就能借 ../../admin 跳到没有开放的接口上。
func climbs(path string) bool {
	for seg := range strings.SplitSeq(path, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// asJSON 压掉 JSON 里的空白，省模型的 token；不是 JSON 的文字包成字符串。
func asJSON(data []byte) (json.RawMessage, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	var b bytes.Buffer
	if json.Compact(&b, data) == nil {
		return b.Bytes(), nil
	}
	if !utf8.Valid(data) {
		return nil, errors.New("响应不是文本")
	}
	return json.Marshal(string(data))
}

func refuse(msg string) gateway.Result {
	b, _ := json.Marshal(map[string]string{"error": msg})
	return gateway.Result{JSON: b, IsError: true}
}
