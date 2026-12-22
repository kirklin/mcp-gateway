// Package demo 是一个很小的订单服务，给本机试用和测试当后端。它对网关一无所知，就是一个普通的 HTTP 接口。
package demo

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"
)

//go:embed openapi.yaml
var document []byte

// Order 是一个订单。
type Order struct {
	ID            string   `json:"id"`
	Status        string   `json:"status"`
	AmountCents   int      `json:"amountCents"`
	RefundedCents int      `json:"refundedCents"`
	Buyer         string   `json:"buyer"`
	Items         []string `json:"items,omitempty"`
	Note          string   `json:"note,omitempty"`
}

// New 返回一个有几条示例数据的订单服务。数据只在内存里。
func New() http.Handler {
	var mu sync.Mutex
	orders := []Order{
		{ID: "A1004", Status: "paid", AmountCents: 45900, Buyer: "陈一", Items: []string{"降噪耳机"}},
		{ID: "A1003", Status: "shipped", AmountCents: 8800, Buyer: "林二", Items: []string{"咖啡豆 500g", "滤纸"}},
		{ID: "A1002", Status: "paid", AmountCents: 129900, Buyer: "张三", Items: []string{"机械键盘", "键帽"}, Note: "周末送货"},
		{ID: "A1001", Status: "refunded", AmountCents: 2500, RefundedCents: 2500, Buyer: "李四", Items: []string{"手机壳"}},
	}
	find := func(id string) *Order {
		if i := slices.IndexFunc(orders, func(o Order) bool { return o.ID == id }); i >= 0 {
			return &orders[i]
		}
		return nil
	}
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	missing := map[string]string{"error": "订单不存在"}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		w.Write(document)
	})
	mux.HandleFunc("GET /orders", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 10
		}
		found := []Order{}
		for _, o := range orders {
			if want := r.URL.Query().Get("status"); (want == "" || o.Status == want) && len(found) < limit {
				o.Items = nil
				found = append(found, o)
			}
		}
		reply(w, 200, map[string]any{"orders": found})
	})
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if o := find(r.PathValue("id")); o != nil {
			reply(w, 200, o)
			return
		}
		reply(w, 404, missing)
	})
	mux.HandleFunc("POST /orders/{id}/refund", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var in struct {
			AmountCents int    `json:"amountCents"`
			Reason      string `json:"reason"`
		}
		o := find(r.PathValue("id"))
		switch err := json.NewDecoder(r.Body).Decode(&in); {
		case o == nil:
			reply(w, 404, missing)
		case err != nil || in.AmountCents < 1:
			reply(w, 400, map[string]string{"error": "amountCents 需大于0"})
		case o.RefundedCents+in.AmountCents > o.AmountCents:
			reply(w, 409, map[string]string{"error": "退款金额不能超过订单金额"})
		default:
			o.RefundedCents += in.AmountCents
			if o.RefundedCents == o.AmountCents {
				o.Status = "refunded"
			}
			if in.Reason != "" {
				o.Note = in.Reason
			}
			reply(w, 200, o)
		}
	})
	return mux
}
