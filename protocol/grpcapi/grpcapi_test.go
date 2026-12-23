package grpcapi

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	reflect "google.golang.org/grpc/reflection"
	v1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	v1alpha "google.golang.org/grpc/reflection/grpc_reflection_v1alpha"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"mcp-gateway/gateway"
	"mcp-gateway/protocol/egress"
)

const shop = `
name: "shop.proto" package: "shop" syntax: "proto3" dependency: "google/protobuf/timestamp.proto"
enum_type { name: "Status" value { name: "UNKNOWN" number: 0 } value { name: "PAID" number: 7 } }
message_type { name: "Order"
  field { name: "order_id" json_name: "orderId" number: 3 type: TYPE_INT64 label: LABEL_OPTIONAL }
  field { name: "status" json_name: "status" number: 9 type: TYPE_ENUM type_name: ".shop.Status" label: LABEL_OPTIONAL }
  field { name: "created" json_name: "created" number: 12 type: TYPE_MESSAGE type_name: ".google.protobuf.Timestamp" label: LABEL_OPTIONAL }
  field { name: "parts" json_name: "parts" number: 15 type: TYPE_MESSAGE type_name: ".shop.Order" label: LABEL_REPEATED }
  field { name: "labels" json_name: "labels" number: 20 type: TYPE_MESSAGE type_name: ".shop.Order.LabelsEntry" label: LABEL_REPEATED }
  field { name: "card" json_name: "card" number: 30 type: TYPE_STRING label: LABEL_OPTIONAL oneof_index: 0 }
  field { name: "cash" json_name: "cash" number: 31 type: TYPE_BOOL label: LABEL_OPTIONAL oneof_index: 0 }
  field { name: "quantity" json_name: "quantity" number: 40 type: TYPE_INT32 label: LABEL_OPTIONAL }
  oneof_decl { name: "payment" }
  nested_type { name: "LabelsEntry" options { map_entry: true }
    field { name: "key" json_name: "key" number: 1 type: TYPE_STRING label: LABEL_OPTIONAL }
    field { name: "value" json_name: "value" number: 2 type: TYPE_STRING label: LABEL_OPTIONAL } } }
service { name: "Shop"
  method { name: "Get" input_type: ".shop.Order" output_type: ".shop.Order" options { idempotency_level: NO_SIDE_EFFECTS } }
  method { name: "Refund" input_type: ".shop.Order" output_type: ".shop.Order" }
  method { name: "Watch" input_type: ".shop.Order" output_type: ".shop.Order" server_streaming: true } }`

// start 启动一个真的 gRPC 服务。Get 原样返回；Refund 返回请求头里指定的状态码。
func start(t *testing.T, old bool) (string, *metadata.MD) {
	_ = timestamppb.File_google_protobuf_timestamp_proto
	fd := new(descriptorpb.FileDescriptorProto)
	if err := prototext.Unmarshal([]byte(shop), fd); err != nil {
		t.Fatal(err)
	}
	set := &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{
		protodesc.ToFileDescriptorProto(timestamppb.File_google_protobuf_timestamp_proto), fd}}
	files, err := protodesc.NewFiles(set)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := files.FindDescriptorByName("shop.Order")
	seen := &metadata.MD{}
	method := func(name string, code codes.Code) grpc.MethodDesc {
		return grpc.MethodDesc{MethodName: name, Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
			*seen, _ = metadata.FromIncomingContext(ctx)
			m := dynamicpb.NewMessage(d.(protoreflect.MessageDescriptor))
			if err := dec(m); err != nil {
				return nil, err
			}
			if want := seen.Get("x-code"); len(want) > 0 {
				var c codes.Code
				c.UnmarshalJSON([]byte(`"` + want[0] + `"`))
				return nil, status.Error(c, "说明")
			}
			return m, nil
		}}
	}
	s := grpc.NewServer()
	s.RegisterService(&grpc.ServiceDesc{ServiceName: "shop.Shop", HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{method("Get", 0), method("Refund", 0)}}, nil)
	opts := reflect.ServerOptions{Services: s, DescriptorResolver: files}
	if old {
		v1alpha.RegisterServerReflectionServer(s, reflect.NewServer(opts))
	} else {
		v1.RegisterServerReflectionServer(s, reflect.NewServerV1(opts))
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(l)
	t.Cleanup(s.Stop)
	return l.Addr().String(), seen
}

func TestImportAndCall(t *testing.T) {
	for name, old := range map[string]bool{"v1": false, "v1alpha": true} {
		t.Run(name, func(t *testing.T) {
			addr, seen := start(t, old)
			p := New(http.DefaultClient)
			c, err := p.Import(t.Context(), gateway.Source{URL: addr})
			if err != nil {
				t.Fatal(err)
			}
			if len(c.Tools) != 2 || c.Tools[0].Name != "Shop_Get" || c.Tools[0].Write || !c.Tools[1].Write {
				t.Fatalf("工具不对：%+v", c.Tools)
			}
			if !slices.ContainsFunc(c.Skipped, func(s string) bool { return strings.Contains(s, "shop.Shop.Watch：暂不支持流式接口") }) {
				t.Errorf("流式接口应该报出来：%q", c.Skipped)
			}
			f, err := p.Compile(c.Tools[0])
			if err != nil {
				t.Fatal(err)
			}
			args := `{"orderId":"9007199254740993","status":"PAID","created":"2026-12-22T01:02:03Z","parts":[{"orderId":"2"}],"labels":{"a":"b"},"card":"visa"}`
			res, err := f(t.Context(), gateway.Call{Args: json.RawMessage(args), Header: http.Header{"Authorization": {"Bearer internal"}}})
			if err != nil || res.IsError {
				t.Fatal(string(res.JSON), err)
			}
			var got struct {
				OrderID, Status, Created, Card string
				Quantity                       *int
				Parts                          []struct{ OrderID string }
				Labels                         map[string]string
			}
			json.Unmarshal(res.JSON, &got)
			if got.OrderID != "9007199254740993" || got.Status != "PAID" || got.Created != "2026-12-22T01:02:03Z" || got.Card != "visa" ||
				got.Parts[0].OrderID != "2" || got.Labels["a"] != "b" || got.Quantity == nil {
				t.Errorf("往返后不一致（值为 0 的 quantity 也应该出现）：%s", res.JSON)
			}
			if a := seen.Get("authorization"); len(a) != 1 || a[0] != "Bearer internal" {
				t.Errorf("凭证没有带到：%v", *seen)
			}
		})
	}
}

func TestStatus(t *testing.T) {
	addr, _ := start(t, false)
	p := New(http.DefaultClient)
	c, err := p.Import(t.Context(), gateway.Source{URL: addr})
	if err != nil {
		t.Fatal(err)
	}
	f, err := p.Compile(c.Tools[1])
	if err != nil {
		t.Fatal(err)
	}
	for code, refused := range map[string]bool{"NOT_FOUND": true, "INVALID_ARGUMENT": true, "UNAVAILABLE": false, "INTERNAL": false, "UNAUTHENTICATED": false} {
		res, err := f(t.Context(), gateway.Call{Args: json.RawMessage(`{}`), Header: http.Header{"X-Code": {code}}})
		if res.IsError != refused || (err == nil) != refused {
			t.Errorf("%s：IsError=%v err=%v", code, res.IsError, err)
		}
		if err != nil && code != "UNAVAILABLE" && strings.Contains(err.Error(), "说明") {
			t.Errorf("%s：后端写的说明不该进日志：%v", code, err)
		}
		if errors.Is(err, gateway.ErrUnauthorized) != (code == "UNAUTHENTICATED") {
			t.Errorf("%s：凭证失效要认得出来：%v", code, err)
		}
	}
	if res, err := f(t.Context(), gateway.Call{Args: json.RawMessage(`{"card":"a","cash":true}`)}); err != nil || !res.IsError {
		t.Errorf("oneof 填了两个应该被拒绝：%+v %v", res, err)
	}
}

func TestSchema(t *testing.T) {
	addr, _ := start(t, false)
	c, err := New(http.DefaultClient).Import(t.Context(), gateway.Source{URL: addr})
	if err != nil {
		t.Fatal(err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(c.Tools[0].InputSchema, &s); err != nil {
		t.Fatal(err)
	}
	r, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for args, ok := range map[string]bool{
		`{"orderId":"1","parts":[{"parts":[{"status":"PAID"}]}]}`: true,
		`{"orderId":1}`:                         false,
		`{"status":"NOPE"}`:                     false,
		`{"parts":[{"parts":[{"typo":true}]}]}`: false,
	} {
		var v any
		json.Unmarshal([]byte(args), &v)
		if err := r.Validate(v); (err == nil) != ok {
			t.Errorf("%s：%v", args, err)
		}
	}
	if !strings.Contains(string(c.Tools[0].InputSchema), "payment 这组字段只能填写一个") {
		t.Error("oneof 应该在说明里写清楚")
	}
}

// TestDocument 服务没开反射时，用 protoc 生成的描述符文件也能导入，结果要和反射一样能调用。
func TestDocument(t *testing.T) {
	addr, _ := start(t, false)
	fd := new(descriptorpb.FileDescriptorProto)
	if err := prototext.Unmarshal([]byte(shop), fd); err != nil {
		t.Fatal(err)
	}
	raw, err := proto.Marshal(&descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{fd}}) // 没带上 timestamp.proto，要能自己补
	if err != nil {
		t.Fatal(err)
	}
	p := New(http.DefaultClient)
	c, err := p.Import(t.Context(), gateway.Source{URL: addr, Document: raw})
	if err != nil || len(c.Tools) != 2 || c.Tools[0].Key != "/shop.Shop/Get" || c.Tools[0].Host != addr {
		t.Fatalf("%+v %v", c, err)
	}
	if got := strings.Join(c.Tools[0].Fields, " "); !strings.HasPrefix(got, "orderId status created parts labels card cash quantity parts.orderId") {
		t.Errorf("返回字段：%s", got)
	}
	f, err := p.Compile(c.Tools[0])
	if err != nil {
		t.Fatal(err)
	}
	if res, err := f(t.Context(), gateway.Call{Args: json.RawMessage(`{"orderId":"5"}`)}); err != nil || !strings.Contains(string(res.JSON), `"5"`) {
		t.Errorf("%s %v", res.JSON, err)
	}
	if _, err := f(t.Context(), gateway.Call{Args: json.RawMessage(`{}`), Query: map[string][]string{"k": {"v"}}}); err == nil {
		t.Error("gRPC 没有网址参数，凭证放错地方要报错，不能悄悄不带")
	}
	// 描述符文件也可以放在公司的接口仓库里，按地址下载。
	status := 200
	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		w.Write(raw)
	}))
	defer repo.Close()
	from := gateway.Source{URL: addr, Options: map[string]string{"descriptor": repo.URL + "/shop.binpb"}}
	if d, err := p.Import(t.Context(), from); err != nil || len(d.Tools) != len(c.Tools) || string(d.Tools[0].Binding) != string(c.Tools[0].Binding) {
		t.Errorf("从地址下载，结果要和直接上传一样：%v", err)
	}
	for code, want := range map[int]string{401: "下载描述符文件失败，该地址需登录后访问", 404: "下载描述符文件失败：上游服务返回404，请检查地址"} {
		status = code
		if _, err := p.Import(t.Context(), from); err == nil || err.Error() != want || errors.Is(err, gateway.ErrUnauthorized) {
			t.Errorf("下载返回 %d：%v，应为 %s", code, err, want)
		}
	}
	if _, err := p.Import(t.Context(), gateway.Source{URL: addr, Document: []byte("hello")}); err == nil {
		t.Error("不是描述符文件应该报错")
	}
	wrong := c.Tools[0]
	wrong.Host = "other:1"
	if _, err := p.Compile(wrong); err == nil {
		t.Error("注册的主机和真正要去的不一致，应该编译失败")
	}
}

// instances 是假的地址簿，把一个主机名指到几台实例。
type instances []string

func (i instances) Resolve(context.Context, string, string) ([]string, error) { return i, nil }

// TestManyInstances 服务有几台实例时，反射和调用都要正常，每台都分到请求。
func TestManyInstances(t *testing.T) {
	one, seenOne := start(t, false)
	two, seenTwo := start(t, false)
	p := New(http.DefaultClient, egress.NewNetwork(instances{one, two}, nil).GRPC()...)
	c, err := p.Import(t.Context(), gateway.Source{URL: "shop.internal:9090"})
	if err != nil {
		t.Fatal(err)
	}
	call, err := p.Compile(c.Tools[0])
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if res, err := call(t.Context(), gateway.Call{Args: json.RawMessage(`{}`)}); err != nil || res.IsError {
			t.Fatal(string(res.JSON), err)
		}
	}
	for _, seen := range []*metadata.MD{seenOne, seenTwo} {
		if a := seen.Get(":authority"); len(a) != 1 || a[0] != "shop.internal:9090" {
			t.Errorf("两台都要分到请求，并保持原来的服务名：%v", *seen)
		}
	}
	// 连不上时，说明里要能看出原因。
	p = New(http.DefaultClient, egress.NewNetwork(instances{"127.0.0.1:1", "127.0.0.1:2"}, nil).GRPC()...)
	if _, err := p.Import(t.Context(), gateway.Source{URL: "shop.internal:9090"}); err == nil || !strings.Contains(gateway.Reason(err), "请检查地址和服务状态") {
		t.Errorf("%v", err)
	}
}
