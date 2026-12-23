package discovery

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mcp-gateway/gateway"
)

func TestCatalog(t *testing.T) {
	var body string
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Key") != "SECRET" {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	q := Query{URL: srv.URL + "/dir/services.json", Credential: gateway.Credential{Header: http.Header{"X-Key": {"SECRET"}}}}
	inside, outside := Catalog(http.DefaultClient, false), Catalog(http.DefaultClient, true)

	body = `{"services": [
		{"id": "svc-1", "name": "orders", "protocol": "http", "url": "/orders/openapi.json", "options": {"baseURL": "http://orders"}, "owners": ["role:team-orders"], "description": "订单"},
		{"name": "stock", "protocol": "grpc", "url": "stock.internal:9090", "options": {"tls": "true"}},
		{"name": "wiki", "protocol": "mcp", "url": "https://wiki.internal/mcp"}
	]}`
	all, skipped, err := inside.Find(t.Context(), q)
	if err != nil || len(all) != 3 || len(skipped) != 0 {
		t.Fatalf("%+v %v %v", all, skipped, err)
	}
	if e := all[0]; e.Key != "svc-1" || e.URL != srv.URL+"/orders/openapi.json" || e.Options["baseURL"] != "http://orders" || e.Owners[0] != "role:team-orders" || e.Description != "订单" {
		t.Errorf("%+v", e)
	}
	if e := all[1]; e.Key != "stock" || e.URL != "stock.internal:9090" {
		t.Errorf("gRPC 的地址不是网址，不能补全：%+v", e)
	}
	// 第三方的目录，里面的服务都按第三方的接，不能访问内网。
	all, skipped, err = outside.Find(t.Context(), q)
	if err != nil || len(all) != 2 || all[0].Protocol != "http-ext" || all[1].Protocol != "mcp-ext" || len(skipped) != 1 || !strings.HasPrefix(skipped[0], "stock：") {
		t.Errorf("%+v %v %v", all, skipped, err)
	}

	body = `{"linkset": [
		{"anchor": "https://dev.example.com/apis/foo_api", "service-desc": [{"href": "/foo.wsdl", "type": "application/wsdl+xml"}, {"href": "/foo.yaml", "type": "application/yaml"}]},
		{"anchor": "https://pay.example.com/", "service-desc": [{"href": "https://docs.example.com/pay", "title": "支付"}]},
		{"anchor": "/apis/none", "service-doc": [{"href": "/none.html"}]},
		{"anchor": "/more", "api-catalog": [{"href": "/more/catalog"}]}
	]}`
	all, skipped, err = inside.Find(t.Context(), q)
	if err != nil || len(all) != 2 || len(skipped) != 2 {
		t.Fatalf("%+v %v %v", all, skipped, err)
	}
	if e := all[0]; e.Key != "https://dev.example.com/apis/foo_api" || e.Name != "foo_api" || e.Protocol != "http" || e.URL != srv.URL+"/foo.yaml" || e.Options["baseURL"] != e.Key {
		t.Errorf("%+v", e)
	}
	if e := all[1]; e.Name != "支付" || e.URL != "https://docs.example.com/pay" || e.Options["baseURL"] != "https://pay.example.com" {
		t.Errorf("%+v", e)
	}

	if body = `{"services": []}`; true {
		if all, _, err := inside.Find(t.Context(), q); err != nil || len(all) != 0 {
			t.Errorf("空的目录不算错：%v %v", all, err)
		}
	}
	for _, c := range []struct {
		body, want string
		status     int
	}{{`{"openapi": "3.1.0"}`, "该地址不是服务目录", 200}, {`<html>`, "服务目录格式错误", 200}, {"", "无权", 403}, {"", "服务返回404", 404}, {"", "服务返回500", 500}} {
		body, status = c.body, c.status
		if _, _, err := inside.Find(t.Context(), q); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("返回 %d %s：%v，应包含 %s", c.status, c.body, err, c.want)
		}
	}
	q.Credential = gateway.Credential{Query: map[string][]string{"key": {"SECRET"}}}
	if _, _, err := inside.Find(t.Context(), q); err == nil || !strings.Contains(err.Error(), "无权") {
		t.Errorf("%v", err)
	}
	q.URL = "http://127.0.0.1:1/x"
	if _, _, err := inside.Find(t.Context(), q); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("连不上时，错误里不能带出网址参数中的凭证：%v", err)
	}
}

func TestKubernetes(t *testing.T) {
	const token = "sa-token"
	type obj = map[string]any
	item := func(ns, name string, notes obj, ports ...obj) obj {
		return obj{"metadata": obj{"namespace": ns, "name": name, "annotations": notes}, "spec": obj{"ports": ports}}
	}
	pages := map[string]obj{
		"/api/v1/services?": {"metadata": obj{"continue": "p2"}, "items": []obj{
			item("shop", "orders", obj{"mcp-gateway/owners": "role:team-orders, alice", "mcp-gateway/description": "订单"}, obj{"port": 80}),
			item("shop", "stock", nil, obj{"name": "grpc", "port": 9090}),
		}},
		"/api/v1/services?p2": {"items": []obj{
			item("docs", "wiki", obj{"mcp-gateway/protocol": "mcp", "mcp-gateway/name": "知识库"}, obj{"name": "metrics", "port": 9100}, obj{"name": "mcp-main", "port": 8080}),
			item("shop", "secure", obj{"mcp-gateway/path": "v3/api-docs", "mcp-gateway/base-path": "api/"}, obj{"name": "https", "port": 8443, "appProtocol": "https"}),
			item("shop", "two", nil, obj{"name": "a", "port": 1}, obj{"name": "b", "port": 2}),
			item("shop", "picked", obj{"mcp-gateway/port": "b", "mcp-gateway/tls": "false"}, obj{"name": "a", "port": 1}, obj{"name": "b", "port": 443}),
			item("shop", "typo", obj{"mcp-gateway/protocol": "soap"}, obj{"port": 80}),
			item("shop", "none", obj{"mcp-gateway/port": "9"}, obj{"port": 80}),
		}},
		"/api/v1/namespaces/shop/services?": {"items": []obj{item("shop", "orders", nil, obj{"port": 80})}},
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.URL.Query().Get("labelSelector") != "mcp-gateway/expose=true" {
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(pages[r.URL.Path+"?"+r.URL.Query().Get("continue")])
	}))
	defer srv.Close()
	dir := t.TempDir()
	c := Cluster{Addr: srv.URL, Token: filepath.Join(dir, "token"), CA: filepath.Join(dir, "ca.crt")}
	if _, _, err := Kubernetes(Cluster{}).Find(t.Context(), Query{}); err == nil || !strings.Contains(err.Error(), "未在 Kubernetes 中运行") {
		t.Errorf("%v", err)
	}
	if _, _, err := Kubernetes(c).Find(t.Context(), Query{}); err == nil || !strings.Contains(err.Error(), "ServiceAccount") {
		t.Errorf("没有令牌：%v", err)
	}
	write := func(path string, data []byte) {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(c.CA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	write(c.Token, []byte("old"))
	if _, _, err := Kubernetes(c).Find(t.Context(), Query{}); err == nil || !strings.Contains(err.Error(), "无权") {
		t.Errorf("%v", err)
	}
	write(c.Token, []byte(token+"\n")) // 令牌会定期更换，要读新的

	all, skipped, err := Kubernetes(c).Find(t.Context(), Query{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Entry{}
	for _, e := range all {
		got[e.Key] = e
	}
	for key, want := range map[string]Entry{
		"shop/orders": {Name: "orders", Protocol: "http", URL: "http://orders.shop.svc/openapi.json", Options: map[string]string{"baseURL": "http://orders.shop.svc"}},
		"shop/stock":  {Name: "stock", Protocol: "grpc", URL: "stock.shop.svc:9090"},
		"docs/wiki":   {Name: "知识库", Protocol: "mcp", URL: "http://wiki.docs.svc:8080/mcp"},
		"shop/secure": {Name: "secure", Protocol: "http", URL: "https://secure.shop.svc:8443/v3/api-docs", Options: map[string]string{"baseURL": "https://secure.shop.svc:8443/api"}},
		"shop/picked": {Name: "picked", Protocol: "http", URL: "http://picked.shop.svc:443/openapi.json", Options: map[string]string{"baseURL": "http://picked.shop.svc:443"}},
	} {
		e := got[key]
		if e.Name != want.Name || e.Protocol != want.Protocol || e.URL != want.URL || fmt.Sprint(e.Options) != fmt.Sprint(want.Options) && len(want.Options) > 0 {
			t.Errorf("%s：得到 %+v，应为 %+v", key, e, want)
		}
	}
	if len(all) != 5 || len(skipped) != 3 {
		t.Errorf("找到 %d 个，跳过 %q", len(all), skipped)
	}
	for i, want := range []string{"shop/two：无法确定端口", `shop/typo：注解 mcp-gateway/protocol 的值"soap"无效`, `shop/none：没有端口"9"`} {
		if !strings.HasPrefix(skipped[i], want) {
			t.Errorf("%q 应以 %q 开头", skipped[i], want)
		}
	}
	e := got["shop/orders"]
	if err := Tidy(&e); err != nil || !slices.Equal(e.Owners, []string{"role:team-orders", "alice"}) || e.Description != "订单" {
		t.Errorf("%+v %v", e, err)
	}
	if all, _, err := Kubernetes(c).Find(t.Context(), Query{Namespaces: []string{"shop"}}); err != nil || len(all) != 1 {
		t.Errorf("只看一个命名空间：%v %v", all, err)
	}
}

func TestTidy(t *testing.T) {
	e := Entry{Name: " 订\x00单\n", Protocol: "http", URL: "http://a ", Options: map[string]string{"a": " ", "b": " x "}, Owners: []string{"", " alice "}, Description: strings.Repeat("长", 600)}
	if err := Tidy(&e); err != nil || e.Name != "订 单" || e.Key != e.Name || e.URL != "http://a" || len(e.Options) != 1 || e.Options["b"] != "x" || len(e.Owners) != 1 || len([]rune(e.Description)) != 500 {
		t.Errorf("%+v %v", e, err)
	}
	for want, e := range map[string]Entry{"缺少名称": {Protocol: "http", URL: "x"}, "缺少协议类型": {Name: "a", URL: "x"}, "缺少地址": {Name: "a", Protocol: "http"}, "选项或负责人过多": {Name: "a", Protocol: "http", URL: "x", Owners: make([]string, 99)}} {
		if err := Tidy(&e); err == nil || err.Error() != want {
			t.Errorf("得到 %v，应为 %s", err, want)
		}
	}
}
