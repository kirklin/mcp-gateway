package grpcapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"mcp-gateway/gateway"
)

func (a *api) Compile(t gateway.Tool) (gateway.CallFunc, error) {
	var b binding
	if err := json.Unmarshal(t.Binding, &b); err != nil {
		return nil, err
	}
	if t.Host != "" && t.Host != b.Target { // 凭证按 Host 放行，两者必须是同一台
		return nil, fmt.Errorf("服务地址 %s 与工具的目标主机 %s 不一致", b.Target, t.Host)
	}
	set := new(descriptorpb.FileDescriptorSet)
	if err := proto.Unmarshal(b.Files, set); err != nil {
		return nil, err
	}
	files, err := protodesc.NewFiles(set)
	if err != nil {
		return nil, err
	}
	service, method, _ := strings.Cut(strings.TrimPrefix(b.Method, "/"), "/")
	d, err := files.FindDescriptorByName(protoreflect.FullName(service).Append(protoreflect.Name(method)))
	if err != nil {
		return nil, err
	}
	m, ok := d.(protoreflect.MethodDescriptor)
	if !ok {
		return nil, fmt.Errorf("%s 不是 gRPC 方法", b.Method)
	}
	conn, err := a.conn(b.Target, b.TLS)
	if err != nil {
		return nil, err
	}

	// 一套通用编解码：读 proto 定义里的字段编号来转换，不用给每个服务生成代码。
	types := dynamicpb.NewTypes(files)
	decode := protojson.UnmarshalOptions{Resolver: types}
	encode := protojson.MarshalOptions{Resolver: types, EmitDefaultValues: true} // 不加的话，值为 0 的字段会消失

	return func(ctx context.Context, c gateway.Call) (gateway.Result, error) {
		if len(c.Query) > 0 {
			return gateway.Result{}, errQuery
		}
		in, out := dynamicpb.NewMessage(m.Input()), dynamicpb.NewMessage(m.Output())
		if err := decode.Unmarshal(c.Args, in); err != nil {
			return refuse("InvalidArgument", err.Error())
		}
		if err := conn.Invoke(withHeader(ctx, c.Header), b.Method, in, out); err != nil {
			s := status.Convert(err)
			if answered[s.Code()] {
				return refuse(s.Code().String(), s.Message())
			}
			if s.Code() == codes.Unauthenticated {
				return gateway.Result{}, fmt.Errorf("%s 返回 %s：%w", b.Method, s.Code(), gateway.ErrUnauthorized)
			}
			if s.Code() != codes.Unavailable { // 连不上的原因要留着排查；其他说明是后端写的，可能有敏感数据，不进日志
				err = fmt.Errorf("%s 返回 %s", b.Method, s.Code())
			}
			return gateway.Result{}, err
		}
		raw, err := encode.Marshal(out)
		return gateway.Result{JSON: raw}, err
	}, nil
}

// answered 是后端明确拒绝的状态码，模型看了可以改参数重试。其余的算故障。
var answered = map[codes.Code]bool{
	codes.InvalidArgument: true, codes.NotFound: true, codes.AlreadyExists: true,
	codes.PermissionDenied: true, codes.ResourceExhausted: true, codes.FailedPrecondition: true,
	codes.Aborted: true, codes.OutOfRange: true,
}

func refuse(code, msg string) (gateway.Result, error) {
	b, err := json.Marshal(map[string]string{"code": code, "message": msg})
	return gateway.Result{JSON: b, IsError: true}, err
}
