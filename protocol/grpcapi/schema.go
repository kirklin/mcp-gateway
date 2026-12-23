package grpcapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
)

type schema = map[string]any

// inputSchema 按 protobuf 官方的 JSON 映射规则描述一个消息。
func inputSchema(m protoreflect.MessageDescriptor) (json.RawMessage, error) {
	root, known := wellKnown[m.FullName()]
	if known && root["type"] != "object" {
		return nil, fmt.Errorf("暂不支持参数类型 %s", m.FullName())
	}
	defs := defs{}
	if !known {
		root = defs.object(m)
	}
	root = maps.Clone(root)
	if len(defs) > 0 {
		root["$defs"] = defs
	}
	return json.Marshal(root)
}

// fieldPaths 列出返回里有哪些字段，由浅到深，最多 40 个。
func fieldPaths(m protoreflect.MessageDescriptor) []string {
	type at struct {
		prefix string
		m      protoreflect.MessageDescriptor
	}
	var out []string
	for queue := []at{{m: m}}; len(queue) > 0; queue = queue[1:] {
		here := queue[0]
		if _, known := wellKnown[here.m.FullName()]; known {
			continue
		}
		for i := range here.m.Fields().Len() {
			f := here.m.Fields().Get(i)
			path := here.prefix + f.JSONName()
			if out = append(out, path); len(out) == 40 {
				return out
			}
			if f.Message() != nil && !f.IsMap() && strings.Count(path, ".") < 2 {
				queue = append(queue, at{path + ".", f.Message()})
			}
		}
	}
	return out
}

type defs map[string]any

func (d defs) object(m protoreflect.MessageDescriptor) schema {
	props, required := schema{}, []string{}
	for i := range m.Fields().Len() {
		f := m.Fields().Get(i)
		props[f.JSONName()] = d.field(f)
		if f.Cardinality() == protoreflect.Required {
			required = append(required, f.JSONName())
		}
	}
	s := schema{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func (d defs) field(f protoreflect.FieldDescriptor) schema {
	var s schema
	switch {
	case f.IsMap():
		s = schema{"type": "object", "additionalProperties": d.value(f.MapValue())}
	case f.IsList():
		s = schema{"type": "array", "items": d.value(f)}
	default:
		s = d.value(f)
	}
	desc := comment(f)
	if o := f.ContainingOneof(); o != nil && !o.IsSynthetic() {
		desc = strings.TrimSpace(fmt.Sprintf("%s（%s 这组字段只能填写一个）", desc, o.Name()))
	}
	if desc != "" {
		s["description"] = desc
	}
	return s
}

func (d defs) value(f protoreflect.FieldDescriptor) schema {
	switch f.Kind() {
	case protoreflect.BoolKind:
		return schema{"type": "boolean"}
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return schema{"type": "integer"}
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return schema{"type": "integer", "minimum": 0}
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return maps.Clone(int64Schema)
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return maps.Clone(uint64Schema)
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return schema{"type": "number"}
	case protoreflect.BytesKind:
		return schema{"type": "string", "contentEncoding": "base64"}
	case protoreflect.EnumKind:
		if f.Enum().FullName() == "google.protobuf.NullValue" {
			return schema{"type": "null"}
		}
		names := []string{}
		for i := range f.Enum().Values().Len() {
			names = append(names, string(f.Enum().Values().Get(i).Name()))
		}
		return schema{"type": "string", "enum": names}
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return d.message(f.Message())
	}
	return schema{"type": "string"}
}

func (d defs) message(m protoreflect.MessageDescriptor) schema {
	if s, ok := wellKnown[m.FullName()]; ok {
		return maps.Clone(s)
	}
	name := string(m.FullName())
	if _, ok := d[name]; !ok {
		d[name] = nil // 先占住位置，遇到引用自己的消息才不会没完没了
		d[name] = d.object(m)
	}
	return schema{"$ref": "#/$defs/" + name}
}

// 64 位整数用字符串传：很多客户端把 JSON 数字当浮点数，超过 2^53 就不准了。
var (
	int64Schema  = schema{"type": "string", "pattern": "^-?[0-9]+$"}
	uint64Schema = schema{"type": "string", "pattern": "^[0-9]+$"}
)

// wellKnown 是 protobuf 自带、JSON 写法特殊的类型。
var wellKnown = map[protoreflect.FullName]schema{
	"google.protobuf.Empty":       {"type": "object", "properties": schema{}, "additionalProperties": false},
	"google.protobuf.Struct":      {"type": "object"},
	"google.protobuf.Value":       {},
	"google.protobuf.ListValue":   {"type": "array"},
	"google.protobuf.Any":         {"type": "object", "required": []string{"@type"}},
	"google.protobuf.Timestamp":   {"type": "string", "format": "date-time"},
	"google.protobuf.Duration":    {"type": "string", "pattern": `^-?[0-9]+(\.[0-9]+)?s$`},
	"google.protobuf.FieldMask":   {"type": "string"},
	"google.protobuf.BoolValue":   {"type": "boolean"},
	"google.protobuf.StringValue": {"type": "string"},
	"google.protobuf.BytesValue":  {"type": "string", "contentEncoding": "base64"},
	"google.protobuf.Int32Value":  {"type": "integer"},
	"google.protobuf.UInt32Value": {"type": "integer", "minimum": 0},
	"google.protobuf.Int64Value":  int64Schema,
	"google.protobuf.UInt64Value": uint64Schema,
	"google.protobuf.FloatValue":  {"type": "number"},
	"google.protobuf.DoubleValue": {"type": "number"},
}

// comment 取 proto 里的注释。Go 写的服务不会通过反射返回注释，那就得在审核时补。
func comment(d protoreflect.Descriptor) string {
	loc := d.ParentFile().SourceLocations().ByDescriptor(d)
	return strings.TrimSpace(loc.LeadingComments + loc.TrailingComments)
}
