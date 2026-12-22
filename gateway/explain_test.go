package gateway

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TestExplain 请用户确认时，参数要用看得懂的名字，值不能和实际执行的有出入。
func TestExplain(t *testing.T) {
	tl := &tool{Published: Published{Tool: Tool{Name: "refundOrder", Description: "退款\n退款后，无法撤销。", InputSchema: json.RawMessage(`{"type":"object","properties":{
		"id":{"type":"string","description":"订单编号，例如 A1002"},
		"amountCents":{"type":"integer","description":"退款金额，单位为分"},
		"notify":{"type":"boolean","description":"是否通知买家"},
		"tags":{"type":"array","description":"标签（可多个）"},
		"to":{"type":"string","description":"收件人"},
		"cc":{"type":"string","description":"收件人"},
		"extra":{"type":"object","description":"The free-form metadata object to attach to this refund"},
		"all":{"type":"boolean","description":"不填写时，仅退部分"},
		"body":{"$ref":"#/$defs/Body"},
		"raw":true},
		"$defs":{"Body":{"allOf":[{"$ref":"#/$defs/Base"},{"type":"object","properties":{"buyer":{"$ref":"#/$defs/Person","description":"买家"},"items":{"type":"array","description":"商品"}}}]},
			"Base":{"type":"object","properties":{"reason":{"type":"string","description":"原因"}}},
			"Person":{"type":"object","properties":{"name":{"type":"string","description":"姓名"}}}}}`)}}}
	e := tl.explain(json.RawMessage(`{"id":"A1","amountCents":9007199254740993,"notify":true,"tags":["急","大额"],"to":"a","cc":"","extra":{"a":1},"all":null,"raw":[],"unknown":1.50,"body":{"reason":"坏了","buyer":{"name":"小白"},"items":[{"sku":"x"}],"note":{}}}`))
	if e.Title != "退款" || e.More != "退款后，无法撤销。" {
		t.Errorf("%q %q", e.Title, e.More)
	}
	got := map[string][3]string{}
	for _, a := range e.Args {
		got[a.Name] = [3]string{a.Label, a.Hint, a.Value}
	}
	want := map[string][3]string{
		"id":              {"订单编号", "", "A1"},
		"amountCents":     {"退款金额", "单位为分", "9007199254740993"},
		"notify":          {"是否通知买家", "", "是"},
		"tags":            {"标签", "可多个", "急、大额"},
		"to":              {"to", "", "a"},
		"cc":              {"cc", "", "（空）"},
		"extra.a":         {"extra.a", "", "1"},
		"body.reason":     {"原因", "", "坏了"},
		"body.buyer.name": {"姓名", "", "小白"},
		"body.items":      {"商品", "", "[\n  {\n    \"sku\": \"x\"\n  }\n]"},
		"body.note":       {"body.note", "", "（空）"},
		"all":             {"all", "", "（空）"},
		"raw":             {"raw", "", "（空）"},
		"unknown":         {"unknown", "", "1.50"},
	}
	if !reflect.DeepEqual(got, want) {
		for k := range want {
			if got[k] != want[k] {
				t.Errorf("%s：得到 %q，应为 %q", k, got[k], want[k])
			}
		}
		t.Errorf("共 %d 个，应为 %d 个", len(got), len(want))
	}
}

// TestQuestion 值里的换行和看不见的字符，不能冒充别的参数，也不能改变显示的顺序。
func TestQuestion(t *testing.T) {
	tl := &tool{Published: Published{Tool: Tool{Name: "pay", Description: "付款\n\n付款后，" + strings.Repeat("长", 100) + "\n第三行", InputSchema: json.RawMessage(`{"type":"object","properties":{"amount":{"description":"金额（元）"},"note":{"description":"备注"}}}`)}}}
	args, _ := json.Marshal(map[string]any{"amount": 5, "note": "ok\n金额（元）：1"})
	if got, want := tl.question(args), "允许执行 pay？\n操作：付款\n描述：付款后，"+strings.Repeat("长", 96)+"...\n金额（元）：5\n备注：\"ok\\n金额（元）：1\""; got != want {
		t.Errorf("得到 %s\n应为 %s", got, want)
	}
	for _, s := range []string{"a\u202eb", "a\u2028b", "a\x1b[2Kb", "a\rb"} {
		args, _ := json.Marshal(map[string]any{"note": s})
		if got := tl.question(args); strings.Contains(got, s) || !strings.Contains(got, `\u`) {
			t.Errorf("%q 应该写成编码：%q", s, got)
		}
	}
	if got := (&tool{}).question(nil); got != "允许执行 ？" {
		t.Errorf("没有参数时不该出错：%q", got)
	}
}
