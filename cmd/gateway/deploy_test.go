package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"mcp-gateway/control"
)

// manifest 只解析测试关心的部分。
type manifest struct {
	Kind     string
	Metadata struct{ Name string }
	Spec     struct {
		Rules []struct {
			HTTP struct {
				Paths []struct {
					Path     string
					PathType string `yaml:"pathType"`
					Backend  struct{ Service struct{ Name string } }
				}
			}
		}
		Template struct {
			Spec struct {
				Containers []struct{ Args []string }
			}
		}
	}
}

// TestIngress 检查部署文件：每个网页和接口都要交给管理端，agent 的请求都要交给数据面。
// 加了新网页却忘了改部署文件，或忘了保留它的名字，这里会失败。
func TestIngress(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/kubernetes.yaml")
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{} // Deployment 的名字 → 它跑的角色
	var ingress manifest
	for dec := yaml.NewDecoder(bytes.NewReader(raw)); ; {
		var m manifest
		if err := dec.Decode(&m); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		switch m.Kind {
		case "Deployment":
			args := m.Spec.Template.Spec.Containers[0].Args
			roles[m.Metadata.Name] = args[len(args)-1]
		case "Ingress":
			ingress = m
		}
	}
	// 和 Kubernetes 的规则一样：路径最长的优先，一样长时 Exact 优先。Prefix 按 / 分段比较。
	forward := func(path string) string {
		best, name := -1, ""
		for _, p := range ingress.Spec.Rules[0].HTTP.Paths {
			hit, score := path == p.Path, 2*len(p.Path)+1
			if p.PathType == "Prefix" {
				hit, score = path == p.Path || strings.HasPrefix(path, strings.TrimSuffix(p.Path, "/")+"/"), 2*len(p.Path)
			}
			if hit && score > best {
				best, name = score, p.Backend.Service.Name
			}
		}
		return roles[name]
	}
	decide := func(path string) string {
		got := ""
		say := func(s string) http.Handler {
			return http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got = s })
		}
		route("all", say("data"), say("control")).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
		return got
	}

	want := map[string]string{
		"/orders/mcp": "data", "/all/mcp": "data", "/login-help/mcp": "data", "/apis/mcp": "data",
		"/.well-known/oauth-protected-resource/orders/mcp": "data",
		"/": "control", "/api/x/mcp": "control",
	}
	pages := 0
	for _, file := range []string{"../../web/web.go", "../../web/api.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`mux\.Handle(?:Func)?\("[A-Z]+ ([^"]+)"`).FindAllSubmatch(src, -1) {
			path := strings.ReplaceAll(string(m[1]), "{$}", "")
			want[regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(path, "x")] = "control"
			pages++
			if first := strings.Split(path, "/")[1]; first != "" && first != ".well-known" && !slices.Contains(control.Reserved, first) {
				t.Errorf("%s 是网关自己的网页，control.Reserved 里却没有 %s", path, first)
			}
		}
	}
	if pages < 40 {
		t.Fatalf("只找到 %d 个网页和接口，这个测试可能已经失效", pages)
	}
	for path, role := range want {
		if got := decide(path); got != role {
			t.Errorf("route 把 %s 交给了 %s，应该是 %s", path, got, role)
		}
		if got := forward(path); got != role {
			t.Errorf("部署文件把 %s 转给了 %q，应该是 %s", path, got, role)
		}
	}
}

// checkAlerts 检查告警规则里用到的指标都是真有的。
func checkAlerts(t *testing.T, metrics string) {
	raw, err := os.ReadFile("../../deploy/alerts.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var rules struct {
		Groups []struct {
			Rules []struct{ Alert, Expr string }
		}
	}
	if err := yaml.Unmarshal(raw, &rules); err != nil {
		t.Fatal(err)
	}
	used := 0
	for _, r := range rules.Groups[0].Rules {
		for _, name := range regexp.MustCompile(`mcp_[a-z_]+`).FindAllString(r.Expr, -1) {
			used++
			if !strings.Contains(metrics, "# TYPE "+name+" ") {
				t.Errorf("告警“%s”用了不存在的指标 %s", r.Alert, name)
			}
		}
	}
	if used == 0 {
		t.Error("没有找到告警规则")
	}
}
