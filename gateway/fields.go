package gateway

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type node struct {
	all  bool // 整个字段都要
	kids map[string]*node
}

// selectFields 只保留指定字段。点号表示嵌套，遇到数组就逐个元素处理。
func selectFields(raw json.RawMessage, paths []string) (json.RawMessage, error) {
	var v any
	if err := decode(raw, &v); err != nil {
		return nil, err
	}
	root := &node{}
	for _, p := range paths {
		n := root
		for key := range strings.SplitSeq(p, ".") {
			if n.kids == nil {
				n.kids = map[string]*node{}
			}
			if n.kids[key] == nil {
				n.kids[key] = &node{}
			}
			n = n.kids[key]
		}
		n.all = true
	}
	out, ok := root.pick(v)
	if !ok {
		return nil, fmt.Errorf("响应中没有指定的字段。最外层的可用字段：%s。", strings.Join(topKeys(v), "、"))
	}
	return json.Marshal(out)
}

func (n *node) pick(v any) (any, bool) {
	if n.all {
		return v, true
	}
	switch v := v.(type) {
	case []any:
		out := []any{}
		for _, e := range v {
			if p, ok := n.pick(e); ok {
				out = append(out, p)
			}
		}
		return out, len(out) > 0 || len(v) == 0
	case map[string]any:
		out := map[string]any{}
		for key, kid := range n.kids {
			if child, ok := v[key]; ok {
				if p, ok := kid.pick(child); ok {
					out[key] = p
				}
			}
		}
		return out, len(out) > 0
	}
	return nil, false
}

func topKeys(v any) []string {
	if list, ok := v.([]any); ok && len(list) > 0 {
		v = list[0]
	}
	m, _ := v.(map[string]any)
	return slices.Sorted(maps.Keys(m))
}
