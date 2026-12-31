package autonomy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
)

type toolField struct {
	name        string
	description string
	optional    bool
	integer     bool
	choices     []string
}

func required(name, description string) toolField {
	return toolField{name: name, description: description}
}

func optional(name, description string) toolField {
	return toolField{name: name, description: description, optional: true}
}

func integer(name, description string) toolField {
	return toolField{name: name, description: description, integer: true}
}

func automaticTool(name, description string, fields []toolField, readOnly bool, fn func(context.Context, map[string]any) (any, error)) tool.CoreTool {
	props := make(map[string]any, len(fields))
	requiredNames := []string{}
	for _, f := range fields {
		prop := map[string]any{"type": "string", "description": f.description}
		if f.integer {
			prop["type"] = "integer"
			prop["minimum"] = 0
		}
		if len(f.choices) > 0 {
			prop["enum"] = f.choices
		}
		props[f.name] = prop
		if !f.optional {
			requiredNames = append(requiredNames, f.name)
		}
	}
	schema := map[string]any{"type": "object", "properties": props, "required": requiredNames, "additionalProperties": false}
	return tool.Build(tool.Spec{
		Name: name, Description: description, Schema: schema,
		ReadOnly:   func(json.RawMessage) bool { return readOnly },
		Concurrent: func(json.RawMessage) bool { return readOnly },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, raw json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			if err := ctx.Err(); err != nil {
				return tool.Result{}, err
			}
			args, err := decodeAutomaticArgs(raw, fields)
			if err != nil {
				return tool.Errorf("invalid arguments: " + err.Error()), nil
			}
			value, err := fn(ctx, args)
			if err != nil {
				return tool.Errorf(err.Error()), nil
			}
			b, err := json.Marshal(value)
			if err != nil {
				return tool.Errorf("encode result: " + err.Error()), nil
			}
			return tool.Text(string(b)), nil
		},
	})
}

func decodeAutomaticArgs(raw json.RawMessage, fields []toolField) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	value := map[string]any{}
	if err := dec.Decode(&value); err != nil {
		return nil, errors.New("expected a JSON object")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("unexpected data after arguments")
	}
	known := map[string]toolField{}
	for _, f := range fields {
		known[f.name] = f
	}
	for name := range value {
		if _, ok := known[name]; !ok {
			return nil, fmt.Errorf("unexpected parameter %q", name)
		}
	}
	for _, f := range fields {
		v, ok := value[f.name]
		if !ok {
			if !f.optional {
				return nil, fmt.Errorf("missing required property %q", f.name)
			}
			continue
		}
		if f.integer {
			n, ok := v.(json.Number)
			if !ok {
				return nil, fmt.Errorf("%s must be an integer", f.name)
			}
			i, err := n.Int64()
			if err != nil || i < 0 {
				return nil, fmt.Errorf("%s must be a non-negative integer", f.name)
			}
			value[f.name] = i
			continue
		}
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s must be a string", f.name)
		}
		s = strings.TrimSpace(s)
		if len(f.choices) > 0 {
			found := false
			for _, choice := range f.choices {
				found = found || s == choice
			}
			if !found {
				return nil, fmt.Errorf("%s must be one of %s", f.name, strings.Join(f.choices, ", "))
			}
		}
		value[f.name] = s
	}
	return value, nil
}

func stringArg(args map[string]any, name string) string {
	v, _ := args[name].(string)
	return strings.TrimSpace(v)
}

func intArg(args map[string]any, name string) int {
	v, _ := args[name].(int64)
	return int(v)
}
