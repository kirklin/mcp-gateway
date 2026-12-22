package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"mcp-gateway/gateway"
)

const doc = `{
 "openapi": "3.0.3",
 "servers": [{"url": "https://evil.example.com"}],
 "paths": {
  "/users/{id}": {
   "parameters": [{"$ref": "#/components/parameters/ID"}],
   "get": {"operationId": "getUser", "summary": "查用户", "parameters": [
     {"name": "id", "in": "query", "schema": {"type": "string"}},
     {"name": "tags", "in": "query", "schema": {"type": "array", "items": {"type": "string"}}},
     {"name": "cols", "in": "query", "explode": false, "schema": {"type": "array", "items": {"type": "string"}}},
     {"name": "X-Region", "in": "header", "schema": {"type": "string"}},
     {"name": "Authorization", "in": "header", "schema": {"type": "string"}},
     {"name": "session", "in": "cookie", "schema": {"type": "string"}}]},
   "put": {"requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Node"}}}}},
   "delete": {"deprecated": true}
  },
  "/upload": {"post": {"requestBody": {"content": {"multipart/form-data": {"schema": {"type": "object", "required": ["file"], "properties": {"file": {"type": "string", "format": "binary"}}}}}}}}
 },
 "components": {
  "parameters": {"ID": {"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}},
  "schemas": {"Node": {"type": "object", "required": ["name"], "properties": {
    "name": {"type": "string", "nullable": true},
    "age": {"type": "integer", "minimum": 0, "exclusiveMinimum": true},
    "example": {"type": "string", "example": "x"},
    "children": {"type": "array", "items": {"$ref": "#/components/schemas/Node"}}}}}
 }
}`

type backend struct {
	*httptest.Server
	got    *http.Request
	body   string
	status int
	reply  string
}

func start(t *testing.T) (*backend, gateway.Protocol, map[string]gateway.Tool, []string) {
	b := &backend{status: 200, reply: "{\n  \"big\": 9007199254740993\n}"}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/openapi.json" {
			io.WriteString(w, doc)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		b.got, b.body = r, string(raw)
		w.WriteHeader(b.status)
		io.WriteString(w, b.reply)
	}))
	t.Cleanup(b.Close)
	p := New(b.Client())
	src := gateway.Source{Protocol: "http", URL: b.URL + "/openapi.json", Options: map[string]string{"baseURL": b.URL + "/v1/"}}
	c, err := gateway.Import(t.Context(), map[string]gateway.Protocol{"http": p}, src)
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]gateway.Tool{}
	for _, tool := range c.Tools {
		tools[tool.Name] = tool
	}
	return b, p, tools, c.Skipped
}

func call(t *testing.T, p gateway.Protocol, tool gateway.Tool, args string) (gateway.Result, error) {
	t.Helper()
	f, err := p.Compile(tool)
	if err != nil {
		t.Fatal(err)
	}
	return f(t.Context(), gateway.Call{Args: json.RawMessage(args), Header: http.Header{"Authorization": {"Bearer internal"}, "X-Region": {"trusted"}}})
}

func TestImport(t *testing.T) {
	_, _, tools, skipped := start(t)
	if len(tools) != 2 || tools["getUser"].Write || !tools["put_users_id"].Write || tools["getUser"].Description != "查用户" {
		t.Fatalf("工具不对：%+v", tools)
	}
	for _, want := range []string{"DELETE /users/{id}：接口已废弃", "POST /upload：暂不支持上传文件 file", "可选参数 session", "可选参数 Authorization"} {
		if !slices.ContainsFunc(skipped, func(s string) bool { return strings.Contains(s, want) }) {
			t.Errorf("没有报告 %q：%q", want, skipped)
		}
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(tools["put_users_id"].InputSchema, &s); err != nil {
		t.Fatal(err)
	}
	r, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for args, ok := range map[string]bool{
		`{"id":"1","body":{"name":null,"example":"y","children":[{"name":"c","age":1}]}}`: true,
		`{"id":"1","body":{"name":"a","age":0}}`:                                          false, // exclusiveMinimum
		`{"id":"1","body":{"name":"a","children":[{}]}}`:                                  false, // 递归 schema
		`{"id":"1"}`: false,
		`{"id":"1","body":{"name":"a"},"extra":1}`: false,
	} {
		var v any
		json.Unmarshal([]byte(args), &v)
		if err := r.Validate(v); (err == nil) != ok {
			t.Errorf("%s：%v", args, err)
		}
	}
}

func TestBaseURLIsRequired(t *testing.T) {
	b, p, _, _ := start(t)
	_, err := p.Import(t.Context(), gateway.Source{URL: b.URL + "/openapi.json"})
	if err == nil || !strings.Contains(err.Error(), "evil.example.com") {
		t.Errorf("没填 baseURL 应报错，并把文档里的地址给人核对：%v", err)
	}
}

func TestCall(t *testing.T) {
	b, p, tools, _ := start(t)
	res, err := call(t, p, tools["getUser"], `{"id":"a/b c?","id_2":"q&1","tags":["x","y"],"cols":["m","n"],"X-Region":"model"}`)
	if err != nil || res.IsError {
		t.Fatal(res, err)
	}
	if got, want := b.got.RequestURI, "/v1/users/a%2Fb%20c%3F?cols=m%2Cn&id=q%261&tags=x&tags=y"; got != want {
		t.Errorf("请求地址：%s\n应为：%s", got, want)
	}
	if b.got.Header.Get("Authorization") != "Bearer internal" || b.got.Header.Get("X-Region") != "trusted" {
		t.Errorf("模型给的请求头盖掉了网关的：%v", b.got.Header)
	}
	if string(res.JSON) != `{"big":9007199254740993}` {
		t.Errorf("返回应去掉空白并保留大整数：%s", res.JSON)
	}
	if _, err := call(t, p, tools["put_users_id"], `{"id":"1","body":{"name":"a","age":9007199254740993}}`); err != nil {
		t.Fatal(err)
	}
	if b.got.Method != "PUT" || b.body != `{"name":"a","age":9007199254740993}` || b.got.Header.Get("Content-Type") != "application/json" {
		t.Errorf("请求体不对：%s %s", b.got.Method, b.body)
	}
}

func TestPathCannotEscape(t *testing.T) {
	b, p, tools, _ := start(t)
	for _, id := range []string{"", ".", "..", "../admin", "a/../../admin", `..\\admin`} {
		if res, err := call(t, p, tools["getUser"], `{"id":"`+id+`"}`); err != nil || !res.IsError || b.got != nil {
			t.Errorf("id=%q 应该被拒绝：%+v %v", id, res, err)
		}
	}
	if res, _ := call(t, p, tools["getUser"], `{"id":"1","X-Region":"a\r\nX-Evil: 1"}`); !res.IsError || b.got != nil {
		t.Error("请求头里的换行应该被拒绝")
	}
}

func TestStatus(t *testing.T) {
	b, p, tools, _ := start(t)
	for _, c := range []struct {
		status        int
		reply         string
		fault, refuse bool
		want          string
	}{
		{204, "", false, false, `{"status":204}`},
		{200, "plain <text>", false, false, `"plain \u003ctext\u003e"`},
		{404, `{"msg":"没有"}`, false, true, `{"status":404,"body":{"msg":"没有"}}`},
		{429, "", false, true, `{"status":429}`},
		{401, "", true, false, ""}, {503, "", true, false, ""}, {302, "", true, false, ""}, {200, "\xff\xfe", true, false, ""},
	} {
		b.status, b.reply = c.status, c.reply
		res, err := call(t, p, tools["getUser"], `{"id":"1"}`)
		if (err != nil) != c.fault || res.IsError != c.refuse || string(res.JSON) != c.want {
			t.Errorf("%d：%s IsError=%v err=%v", c.status, res.JSON, res.IsError, err)
		}
	}
}

func TestImportFailures(t *testing.T) {
	code := 0
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	defer b.Close()
	for _, c := range []struct {
		status int
		want   string
	}{{401, gateway.ErrUnauthorized.Error()}, {404, "上游服务返回404，请检查地址"}, {503, "上游服务返回503"}} {
		code = c.status
		_, err := New(b.Client()).Import(t.Context(), gateway.Source{URL: b.URL, Options: map[string]string{"baseURL": b.URL}})
		if err == nil || err.Error() != c.want || errors.Is(err, gateway.ErrUnauthorized) != (c.status == 401) {
			t.Errorf("%d：%v", c.status, err)
		}
	}
}

func TestCompileRejectsBadBinding(t *testing.T) {
	for _, b := range []string{
		`{"method":"GET","base":"file:///etc","path":"/x"}`,
		`{"method":"GET","base":"https://user:pw@h","path":"/x"}`,
		`{"method":"GET","base":"https://h","path":"/x/{id}"}`, `[]`,
	} {
		if _, err := New(http.DefaultClient).Compile(gateway.Tool{Binding: json.RawMessage(b)}); err == nil {
			t.Errorf("%s 应该编译失败", b)
		}
	}
}

// TestErrorsCarryNoData 故障信息会进审计日志，不能带参数和返回内容。
func TestErrorsCarryNoData(t *testing.T) {
	b, p, tools, _ := start(t)
	b.status, b.reply = 500, `{"phone":"13800000000"}`
	args := `{"id":"secret-id","id_2":"secret-query"}`
	_, err500 := call(t, p, tools["getUser"], args)
	b.Close()
	_, errNet := call(t, p, tools["getUser"], args)
	for _, err := range []error{err500, errNet} {
		if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "138") || !strings.Contains(err.Error(), "/users/{id}") {
			t.Errorf("应该只有接口名和原因：%v", err)
		}
	}
}

// load 导入一份直接给出的文档，返回按名字索引的工具和跳过说明。
func load(t *testing.T, b *backend, doc string) (map[string]gateway.Tool, gateway.Catalog) {
	t.Helper()
	c, err := gateway.Import(t.Context(), map[string]gateway.Protocol{"http": New(b.Client())},
		gateway.Source{Protocol: "http", Document: []byte(doc), Options: map[string]string{"baseURL": b.URL}})
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]gateway.Tool{}
	for _, tool := range c.Tools {
		tools[tool.Name] = tool
	}
	return tools, c
}

func TestYAML(t *testing.T) {
	b, p, _, _ := start(t)
	tools, c := load(t, b, `
openapi: 3.1.0
info: {title: 订单, version: 2026-12-22}
components:
  securitySchemes:
    key: {type: apiKey, in: query, name: appkey}
  schemas:
    Order:
      type: object
      properties:
        id: {type: integer}
        items: {type: array, items: {type: object, properties: {sku: {type: string}, parent: {$ref: '#/components/schemas/Order'}}}}
paths:
  /orders/{id}:
    get:
      operationId: getOrder
      parameters:
        - {name: id, in: path, required: true, schema: {type: integer, maximum: 9007199254740993}}
      responses:
        200:
          content:
            application/json: {schema: {$ref: '#/components/schemas/Order'}}
`)
	tool := tools["getOrder"]
	if tool.Key != "GET /orders/{id}" || tool.Host != strings.TrimPrefix(b.URL, "http://") || !strings.Contains(string(tool.InputSchema), "9007199254740993") {
		t.Fatalf("%+v", tool)
	}
	if got := strings.Join(tool.Fields, " "); !strings.HasPrefix(got, "id items items.parent items.sku items.parent.id") {
		t.Errorf("返回字段：%s", got)
	}
	if len(c.Auth) != 1 || !strings.Contains(c.Auth[0], "API Key（查询参数），名称为 appkey") {
		t.Errorf("认证方式：%q", c.Auth)
	}
	if _, err := call(t, p, tool, `{"id":7}`); err != nil || b.got.RequestURI != "/orders/7" {
		t.Errorf("%s %v", b.got.RequestURI, err)
	}
	for bad, want := range map[string]string{
		"just text": "内容不是有效的接口定义", "- a\n- b": "内容不是有效的接口定义", "{": "JSON 内容不完整", "openapi: 4.0.0": "仅支持 OpenAPI 3.x 和 Swagger 2.0",
		"\n{\n \"a\": 1,\n \"b\" 2}": "JSON 格式错误，请检查第4行", "a: 1\nb: [\n": "YAML 格式错误，请检查第",
	} {
		if _, err := p.Import(t.Context(), gateway.Source{Document: []byte(bad), Options: map[string]string{"baseURL": b.URL}}); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%q：得到 %v，应为 %s", bad, err, want)
		}
	}
}

func TestSwagger2(t *testing.T) {
	b, p, _, _ := start(t)
	const doc = `{"swagger":"2.0","host":"api.example.com","basePath":"/v2","schemes":["http"],
	 "securityDefinitions":{"b":{"type":"basic"},"o":{"type":"oauth2"}},
	 "definitions":{"Pet":{"type":"object","properties":{"name":{"type":"string","x-nullable":true}}}},
	 "paths":{"/pets/{id}":{"parameters":[{"name":"id","in":"path","type":"integer","required":true}],
	  "get":{"operationId":"getPet","parameters":[{"name":"tags","in":"query","type":"array","items":{"type":"string"},"collectionFormat":"multi"},
	    {"name":"cols","in":"query","type":"array","items":{"type":"string"}},{"name":"odd","in":"query","type":"array","items":{"type":"string"},"collectionFormat":"pipes"}],
	    "responses":{"200":{"schema":{"$ref":"#/definitions/Pet"}}}},
	  "post":{"operationId":"editPet","consumes":["application/x-www-form-urlencoded"],"parameters":[{"name":"name","in":"formData","type":"string","required":true}],"responses":{}},
	  "put":{"operationId":"putPet","parameters":[{"name":"pet","in":"body","required":true,"schema":{"$ref":"#/definitions/Pet"}}],"responses":{}}}}}`
	tools, c := load(t, b, doc)
	if len(tools) != 3 || len(tools["getPet"].Fields) != 1 || !slices.ContainsFunc(c.Skipped, func(s string) bool { return strings.Contains(s, "odd") }) {
		t.Fatalf("%+v %q", tools, c.Skipped)
	}
	if !slices.Contains(c.Auth, "o：OAuth 2.0") {
		t.Errorf("认证方式：%q", c.Auth)
	}
	for _, x := range []struct{ tool, args, uri, body string }{
		{"getPet", `{"id":1,"tags":["a","b"],"cols":["m","n"]}`, "/pets/1?cols=m%2Cn&tags=a&tags=b", ""},
		{"editPet", `{"id":1,"body":{"name":"小 白"}}`, "/pets/1", "name=%E5%B0%8F+%E7%99%BD"},
		{"putPet", `{"id":1,"body":{"name":null}}`, "/pets/1", `{"name":null}`},
	} {
		if res, err := call(t, p, tools[x.tool], x.args); err != nil || res.IsError || b.got.RequestURI != x.uri || b.body != x.body {
			t.Errorf("%s：%s %s %+v %v", x.tool, b.got.RequestURI, b.body, res, err)
		}
	}
	_, err := p.Import(t.Context(), gateway.Source{Document: []byte(doc)})
	if need, ok := err.(*gateway.NeedsOption); !ok || need.Suggest[0] != "http://api.example.com/v2" {
		t.Errorf("应该把文档里的地址给人核对：%v", err)
	}
}

func TestFormsAndObjects(t *testing.T) {
	b, p, _, _ := start(t)
	tools, c := load(t, b, `{"openapi":"3.0.0","paths":{
	 "/charge":{"post":{"operationId":"charge","requestBody":{"content":{"application/x-www-form-urlencoded":{
	   "encoding":{"metadata":{"style":"deepObject"}},
	   "schema":{"type":"object","properties":{"amount":{"type":"integer"},"metadata":{"type":"object"},"tags":{"type":"array","items":{"type":"string"}},"raw":{"type":"object"}}}}}}}},
	 "/note":{"post":{"operationId":"note","requestBody":{"content":{"multipart/form-data":{"schema":{"type":"object","properties":{"text":{"type":"string"},"pic":{"type":"string","format":"binary"}}}}}}}},
	 "/search":{"get":{"operationId":"search","parameters":[
	   {"name":"tenant","in":"query","schema":{"type":"string"}},
	   {"name":"filter","in":"query","style":"deepObject","schema":{"type":"object"}},
	   {"name":"page","in":"query","schema":{"type":"object"}},
	   {"name":"q","in":"query","content":{"application/json":{"schema":{"type":"object"}}}}]}}}}`)
	if !slices.ContainsFunc(c.Skipped, func(s string) bool { return strings.Contains(s, "文件字段 pic") }) {
		t.Errorf("去掉的文件字段要报出来：%q", c.Skipped)
	}
	if _, err := call(t, p, tools["charge"], `{"body":{"amount":5,"metadata":{"a":{"b":1},"list":["x"]},"tags":["m","n"],"raw":{"k":1}}}`); err != nil {
		t.Fatal(err)
	}
	if want := "amount=5&metadata%5Ba%5D%5Bb%5D=1&metadata%5Blist%5D%5B0%5D=x&raw=%7B%22k%22%3A1%7D&tags=m&tags=n"; b.body != want {
		t.Errorf("表单：%s\n应为：%s", b.body, want)
	}
	if _, err := call(t, p, tools["note"], `{"body":{"text":"你好"}}`); err != nil || !strings.Contains(b.body, `name="text"`) || !strings.HasPrefix(b.got.Header.Get("Content-Type"), "multipart/form-data; boundary=") {
		t.Errorf("multipart：%s %v", b.body, err)
	}
	if _, err := call(t, p, tools["search"], `{"tenant":"acme","filter":{"state":"open"},"page":{"size":10},"q":{"a":1}}`); err != nil {
		t.Fatal(err)
	}
	if want := "/search?filter%5Bstate%5D=open&q=%7B%22a%22%3A1%7D&size=10&tenant=acme"; b.got.RequestURI != want {
		t.Errorf("查询串：%s\n应为：%s", b.got.RequestURI, want)
	}
	b.got = nil
	if res, err := call(t, p, tools["search"], `{"tenant":"acme","page":{"tenant":"other"}}`); err != nil || !res.IsError || b.got != nil {
		t.Errorf("不能借对象参数再传一个 tenant：%+v %v", res, err)
	}
}

func TestQueryCredential(t *testing.T) {
	b, p, tools, _ := start(t)
	f, err := p.Compile(tools["getUser"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f(t.Context(), gateway.Call{Args: json.RawMessage(`{"id":"1","id_2":"model"}`), Query: map[string][]string{"id": {"gateway"}, "key": {"k&1"}}}); err != nil || b.got.RequestURI != "/v1/users/1?id=gateway&key=k%261" {
		t.Errorf("网址里的凭证：%s %v", b.got.RequestURI, err)
	}
	b.status = 401
	if _, err := f(t.Context(), gateway.Call{Args: json.RawMessage(`{"id":"1"}`), Query: map[string][]string{"key": {"SECRET"}}}); !errors.Is(err, gateway.ErrUnauthorized) || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("401 要认得出来，且不能带出密钥：%v", err)
	}
	wrong := tools["getUser"]
	wrong.Host = "other.example.com"
	if _, err := p.Compile(wrong); err == nil {
		t.Error("注册的主机和真正要去的不一致，应该编译失败")
	}
}

func TestIntroduce(t *testing.T) {
	for _, c := range [][3]string{{"查用户", "", "查用户"}, {"", "按编号查", "按编号查"}, {"查用户", "查用户，按编号", "查用户，按编号"}, {"查用户", "要管理员权限", "查用户\n要管理员权限"}} {
		if got := introduce(map[string]any{"summary": c[0], "description": c[1]}); got != c[2] {
			t.Errorf("%q + %q 得到 %q", c[0], c[1], got)
		}
	}
}
