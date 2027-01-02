package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
)

// The host keeps flat arguments so existing handlers can consume validated
// integer fields in their canonical decimal form.
type args map[string]string
type field struct {
	name        string
	choices     []string
	min, max    int64
	optional    bool
	description string
}

// ToolField is an opaque field definition used by mode runtimes to register
// their own tools without reaching into engine internals.
type ToolField = field

// ToolArgs contains validated flat tool arguments.
type ToolArgs = args

func TextField(name, description string, optional bool) ToolField {
	return field{name: name, description: description, optional: optional}
}

func ChoiceField(name, description string, choices ...string) ToolField {
	return field{name: name, description: description, choices: choices}
}

func OptionalChoiceField(name, description string, choices ...string) ToolField {
	return field{name: name, description: description, choices: choices, optional: true}
}

func IntegerField(name, description string, minimum, maximum int64, optional bool) ToolField {
	return field{name: name, description: description, min: minimum, max: maximum, optional: optional}
}

// NewTool constructs a host-owned tool exposed to a model session.
func NewTool(name, description string, params []ToolField, run func(ToolArgs) (any, error)) tool.CoreTool {
	return spec(name, description, params, run)
}

// NewContextTool is NewTool with access to the turn context.
func NewContextTool(name, description string, params []ToolField, run func(context.Context, ToolArgs) (any, error)) tool.CoreTool {
	return ctxSpec(name, description, params, run)
}

func fields(names ...string) []field {
	out := make([]field, 0, len(names))
	for _, name := range names {
		out = append(out, field{name: name})
	}
	return out
}
func choice(key string, values ...string) field { return field{name: key, choices: values} }

func pageFields(base []field, directory bool) []field {
	limit, unit := int64(2000), "文本行数，默认 200。base64 模式下为字节数。"
	if directory {
		limit, unit = 512, "每页最多返回的目录项数。"
	}
	base = append(base, field{name: "offset", optional: true, min: 1, max: 1<<53 - 1, description: "从 1 开始的行号或目录序号。"},
		field{name: "limit", optional: true, min: 1, max: limit, description: unit})
	if !directory {
		base = append(base, field{name: "byte_offset", optional: true, min: 0, max: 1<<53 - 1, description: "从 0 开始的字节位置，续读使用 next_byte_offset，不与 offset 同传。"},
			field{name: "format", optional: true, choices: []string{"auto", "text", "base64"}, description: "默认 auto，二进制仅预览。base64 按字节分页。"})
	}
	return base
}

func schemaFor(params []field) map[string]any {
	props := make(map[string]any, len(params))
	required := []any{}
	for _, p := range params {
		prop := map[string]any{"type": "string"}
		if p.max > 0 {
			prop = map[string]any{"type": "integer", "minimum": p.min, "maximum": p.max}
		}
		if len(p.choices) > 0 {
			prop["enum"] = p.choices
		}
		if p.description != "" {
			prop["description"] = p.description
		}
		if !p.optional {
			required = append(required, p.name)
		}
		props[p.name] = prop
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

// Norma implements a JSON Schema subset. Check the same field definitions
// again here for direct tool callers, duplicate keys, enums, bounds and extras.
func decodeArgs(raw json.RawMessage, params []field) (args, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	a := make(args, len(params))
	for d.More() {
		tok, e := d.Token()
		k, ok := tok.(string)
		if e != nil || !ok {
			return nil, errors.New("invalid parameter name")
		}
		if _, ok := a[k]; ok {
			return nil, fmt.Errorf("duplicate parameter %q", k)
		}
		i := slices.IndexFunc(params, func(p field) bool { return k == p.name })
		if i < 0 {
			return nil, fmt.Errorf("unexpected parameter %q", k)
		}
		p := params[i]
		value, e := d.Token()
		if e != nil {
			return nil, e
		}
		if p.max > 0 {
			v, ok := value.(json.Number)
			n, e := v.Int64()
			if !ok || e != nil || n < p.min || n > p.max {
				return nil, fmt.Errorf("%s: expected integer in [%d,%d]", k, p.min, p.max)
			}
			a[k] = strconv.FormatInt(n, 10)
			continue
		}
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%s: expected string", k)
		}
		if len(p.choices) > 0 && !slices.Contains(p.choices, s) {
			return nil, fmt.Errorf("%s: expected one of %s", k, strings.Join(p.choices, ", "))
		}
		a[k] = s
	}
	if end, e := d.Token(); e != nil || end != json.Delim('}') {
		return nil, errors.New("incomplete object")
	}
	if _, e := d.Token(); e != io.EOF {
		return nil, errors.New("unexpected data after arguments")
	}
	for _, p := range params {
		if _, ok := a[p.name]; !ok && !p.optional {
			return nil, fmt.Errorf("missing required property %q", p.name)
		}
	}
	if a["offset"] != "" && (a["byte_offset"] != "" || a["format"] == "base64") {
		return nil, errors.New("use either line offset or byte_offset; base64 accepts byte_offset only")
	}
	return a, nil
}

func spec(name, desc string, params []field, run func(args) (any, error)) tool.CoreTool {
	return ctxSpec(name, desc, params, func(_ context.Context, a args) (any, error) { return run(a) })
}
func ctxSpec(name, desc string, params []field, run func(context.Context, args) (any, error)) tool.CoreTool {
	// Only explicitly reviewed, independent reads may share a scheduling slot.
	var read bool
	switch name {
	case "web_search", "web_fetch", "image_search", "list_files", "read_file", "read_attachment", "list_uploads", "vpn_status", "platform_probe", "material_status", "project_status", "team_status", "inbox",
		"discover_contest", "project_events", "conversation_list", "conversation_get", "session_list", "session_status", "session_history", "delivery_history":
		read = true
	}
	return tool.Build(tool.Spec{Name: name, Description: desc, Schema: schemaFor(params),
		ReadOnly:   func(json.RawMessage) bool { return read },
		Concurrent: func(json.RawMessage) bool { return read },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, raw json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			if err := ctx.Err(); err != nil {
				return tool.Result{}, err
			}
			a, err := decodeArgs(raw, params)
			if err != nil {
				return tool.Errorf("invalid arguments: " + err.Error()), nil
			}
			out, err := run(ctx, a)
			if err != nil {
				return tool.Errorf(err.Error()), nil
			}
			return tool.Text(marshal(out)), nil
		}})
}
