// Package grpcapi 把 gRPC 接口变成工具。接口定义来自服务端反射，或者描述符文件：直接上传，或者给出下载地址。
package grpcapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	rpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"mcp-gateway/gateway"
)

type api struct {
	client *http.Client // 下载描述符文件用
	opts   []grpc.DialOption
	mu     sync.Mutex
	conns  map[string]*grpc.ClientConn
}

func New(client *http.Client, opts ...grpc.DialOption) gateway.Protocol {
	return &api{client: client, opts: opts, conns: map[string]*grpc.ClientConn{}}
}

type binding struct {
	Target string `json:"target"` // host:port
	TLS    bool   `json:"tls,omitempty"`
	Method string `json:"method"` // /包名.服务/方法
	Files  []byte `json:"files"`  // 这个服务用到的 proto 定义（FileDescriptorSet），字段编号都在里面
}

// conn 返回到 target 的连接。同一个后端的工具共用一个。
func (a *api) conn(target string, tls bool) (*grpc.ClientConn, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := fmt.Sprint(target, tls)
	if c := a.conns[key]; c != nil {
		return c, nil
	}
	creds := insecure.NewCredentials()
	if tls {
		creds = credentials.NewTLS(nil)
	}
	c, err := grpc.NewClient(target, append(a.opts, grpc.WithTransportCredentials(creds), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxResponse)))...)
	if err == nil {
		a.conns[key] = c
	}
	return c, err
}

const maxResponse = 10 << 20

func withHeader(ctx context.Context, h http.Header) context.Context {
	md := metadata.MD{}
	for k, v := range h {
		md.Append(k, v...)
	}
	return metadata.NewOutgoingContext(ctx, md)
}

func (a *api) Import(ctx context.Context, src gateway.Source) (gateway.Catalog, error) {
	tls := src.Options["tls"] == "true"
	if len(src.Credential.Query) > 0 {
		return gateway.Catalog{}, errQuery
	}
	conn, err := a.conn(src.URL, tls)
	if err != nil {
		return gateway.Catalog{}, err
	}
	ctx, cancel := context.WithCancel(withHeader(ctx, src.Credential.Header))
	defer cancel() // 关掉反射用的流
	var r *reflection
	var services []string
	switch from := src.Options["descriptor"]; {
	case len(src.Document) > 0:
		r, services, err = fromDocument(src.Document)
	case from != "":
		r, services, err = a.download(ctx, from)
	default:
		r, services, err = openReflection(ctx, conn)
	}
	if status.Code(err) == codes.Unauthenticated {
		return gateway.Catalog{}, fmt.Errorf("上游服务返回 Unauthenticated：%w", gateway.ErrUnauthorized)
	}
	if err != nil {
		return gateway.Catalog{}, err
	}
	var out gateway.Catalog
	name := gateway.Namer()
	for _, svc := range services {
		if strings.HasPrefix(svc, "grpc.") {
			out.Skipped = append(out.Skipped, svc+"：gRPC 内置服务")
			continue
		}
		set, err := r.filesFor(svc)
		if err != nil {
			out.Skipped = append(out.Skipped, svc+"："+err.Error())
			continue
		}
		sd, err := findService(set, svc)
		if err != nil {
			out.Skipped = append(out.Skipped, svc+"："+err.Error())
			continue
		}
		files, err := proto.MarshalOptions{Deterministic: true}.Marshal(set)
		if err != nil {
			return out, err
		}
		for i := range sd.Methods().Len() {
			m := sd.Methods().Get(i)
			t, err := toTool(m, binding{Target: src.URL, TLS: tls, Method: "/" + svc + "/" + string(m.Name()), Files: files})
			if err != nil {
				out.Skipped = append(out.Skipped, string(m.FullName())+"："+err.Error())
				continue
			}
			t.Name = name(string(sd.Name()) + "_" + string(m.Name()))
			t.Key, t.Host, t.Fields = "/"+svc+"/"+string(m.Name()), src.URL, fieldPaths(m.Output())
			out.Tools = append(out.Tools, t)
		}
	}
	return out, nil
}

func toTool(m protoreflect.MethodDescriptor, b binding) (t gateway.Tool, err error) {
	if m.IsStreamingClient() || m.IsStreamingServer() {
		return t, errors.New("暂不支持流式接口")
	}
	if t.InputSchema, err = inputSchema(m.Input()); err != nil {
		return t, err
	}
	opts, _ := m.Options().(*descriptorpb.MethodOptions)
	t.Write = opts.GetIdempotencyLevel() != descriptorpb.MethodOptions_NO_SIDE_EFFECTS
	t.Description = comment(m)
	t.Binding, err = json.Marshal(b)
	return t, err
}

func findService(set *descriptorpb.FileDescriptorSet, name string) (protoreflect.ServiceDescriptor, error) {
	files, err := protodesc.NewFiles(set)
	if err != nil {
		return nil, err
	}
	d, err := files.FindDescriptorByName(protoreflect.FullName(name))
	if err != nil {
		return nil, err
	}
	sd, ok := d.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, fmt.Errorf("%s 不是 gRPC 服务", name)
	}
	return sd, nil
}

var errQuery = errors.New("gRPC 服务仅支持在请求头中使用凭证")

// download 从公司的接口仓库下载描述符文件。每次检查都重新下载，所以仓库里更新了就能发现。
func (a *api) download(ctx context.Context, from string) (*reflection, []string, error) {
	raw, err := gateway.Fetch(ctx, a.client, from, gateway.Credential{}, "*/*")
	switch {
	case errors.Is(err, gateway.ErrUnauthorized): // 换一种说法，免得被当成服务本身需要凭证
		return nil, nil, errors.New("下载描述符文件失败，该地址需登录后访问")
	case err != nil:
		return nil, nil, fmt.Errorf("下载描述符文件失败：%w", err)
	}
	return fromDocument(raw)
}

// fromDocument 读 protoc --include_imports --descriptor_set_out 生成的描述符文件。
// 没开反射的服务用它。加上 --include_source_info，proto 里的注释也会变成说明。
func fromDocument(raw []byte) (*reflection, []string, error) {
	set := new(descriptorpb.FileDescriptorSet)
	if err := proto.Unmarshal(raw, set); err != nil || len(set.File) == 0 {
		return nil, nil, errors.New("描述符文件格式错误，需由 protoc 生成")
	}
	r := &reflection{files: map[string]*descriptorpb.FileDescriptorProto{}}
	var services []string
	for _, f := range set.File {
		r.files[f.GetName()] = f
		for _, s := range f.GetService() {
			services = append(services, strings.TrimPrefix(f.GetPackage()+"."+s.GetName(), "."))
		}
	}
	slices.Sort(services)
	return r, services, nil
}

// reflection 是一次反射会话，files 是目前拿到的 proto 文件。读描述符文件时没有 stream。
type reflection struct {
	stream grpc.ClientStream
	files  map[string]*descriptorpb.FileDescriptorProto
}

func openReflection(ctx context.Context, conn *grpc.ClientConn) (*reflection, []string, error) {
	var err error
	for _, v := range []string{"v1", "v1alpha"} { // 老服务只有 v1alpha。两个版本的消息格式一样
		r := &reflection{files: map[string]*descriptorpb.FileDescriptorProto{}}
		r.stream, err = conn.NewStream(ctx, &grpc.StreamDesc{ClientStreams: true, ServerStreams: true},
			"/grpc.reflection."+v+".ServerReflection/ServerReflectionInfo")
		if err != nil {
			return nil, nil, err
		}
		var res *rpb.ServerReflectionResponse
		res, err = r.ask(&rpb.ServerReflectionRequest{MessageRequest: &rpb.ServerReflectionRequest_ListServices{}})
		if err == nil {
			var names []string
			for _, s := range res.GetListServicesResponse().GetService() {
				names = append(names, s.GetName())
			}
			slices.Sort(names)
			return r, names, nil
		}
		if status.Code(err) != codes.Unimplemented {
			return nil, nil, err
		}
	}
	return nil, nil, errors.New("服务未启用反射，请上传描述符文件")
}

func (r *reflection) ask(req *rpb.ServerReflectionRequest) (*rpb.ServerReflectionResponse, error) {
	if err := r.stream.SendMsg(req); err != nil && err != io.EOF { // EOF 的真正原因要从 RecvMsg 拿
		return nil, err
	}
	res := new(rpb.ServerReflectionResponse)
	if err := r.stream.RecvMsg(res); err != nil {
		return nil, err
	}
	if e := res.GetErrorResponse(); e != nil {
		return nil, status.Error(codes.Code(e.GetErrorCode()), e.GetErrorMessage())
	}
	for _, raw := range res.GetFileDescriptorResponse().GetFileDescriptorProto() {
		f := new(descriptorpb.FileDescriptorProto)
		if err := proto.Unmarshal(raw, f); err != nil {
			return nil, err
		}
		r.files[f.GetName()] = f
	}
	return res, nil
}

// filesFor 收集一个服务用到的全部 proto 文件。
func (r *reflection) filesFor(service string) (*descriptorpb.FileDescriptorSet, error) {
	if r.stream != nil {
		if _, err := r.ask(&rpb.ServerReflectionRequest{MessageRequest: &rpb.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: service}}); err != nil {
			return nil, err
		}
	}
	need := map[string]*descriptorpb.FileDescriptorProto{}
	var visit func(name string) error
	visit = func(name string) error {
		if need[name] != nil {
			return nil
		}
		f, err := r.file(name)
		if err != nil {
			return err
		}
		need[name] = f
		for _, dep := range f.GetDependency() {
			if err := visit(dep); err != nil {
				return err
			}
		}
		return nil
	}
	for name, f := range r.files {
		for _, s := range f.GetService() {
			if strings.TrimPrefix(f.GetPackage()+"."+s.GetName(), ".") == service {
				if err := visit(name); err != nil {
					return nil, err
				}
			}
		}
	}
	set := &descriptorpb.FileDescriptorSet{}
	for _, name := range slices.Sorted(maps.Keys(need)) {
		set.File = append(set.File, need[name])
	}
	return set, nil
}

func (r *reflection) file(name string) (*descriptorpb.FileDescriptorProto, error) {
	if f := r.files[name]; f != nil {
		return f, nil
	}
	err := errors.New("生成描述符文件时需添加 --include_imports")
	if r.stream != nil {
		_, err = r.ask(&rpb.ServerReflectionRequest{MessageRequest: &rpb.ServerReflectionRequest_FileByFilename{FileByFilename: name}})
		if f := r.files[name]; f != nil {
			return f, nil
		}
	}
	if d, e := protoregistry.GlobalFiles.FindFileByPath(name); e == nil { // google/protobuf/*.proto，有的服务不返回
		return protodesc.ToFileDescriptorProto(d), nil
	}
	return nil, fmt.Errorf("缺少 proto 文件 %s：%w", name, err)
}
