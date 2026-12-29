package toolmcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	fastjson "github.com/segmentio/encoding/json"
)

// Keep the wire name intact. Only the model-facing alias must fit providers'
// more restrictive function naming rules.
func alias(server, method string) string {
	name := "mcp__" + server + "__" + method
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, name)
	if len(name) <= 64 && name == safe {
		return name
	}
	digest := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%.51s_%x", safe, digest[:6])
}

func compileSchema(raw any) (*jsonschema.Resolved, error) {
	data, err := json.Marshal(raw)
	if err != nil || len(data) > 64<<10 {
		return nil, errors.New("invalid or oversized schema")
	}
	var schema jsonschema.Schema
	if json.Unmarshal(data, &schema) != nil {
		return nil, errors.New("malformed schema")
	}
	// No external reference loader. A schema may refer to its own definitions.
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, errors.New("cannot resolve schema")
	}
	return resolved, nil
}

func adapt(session *mcp.ClientSession, server string, def *mcp.Tool) (tool.CoreTool, error) {
	return buildTool(server, def, session.CallTool, true)
}

// Adapt keeps schema validation and provider naming identical across
// transports. The caller owns the session and authorizes each binding.
func Adapt(server string, def *mcp.Tool, call func(context.Context, *mcp.CallToolParams) (*mcp.CallToolResult, error)) (tool.CoreTool, error) {
	// Project observations rely on the exact JSON/text result. Only ordinary
	// extensions can produce visual artifacts in a session workspace.
	return buildTool(server, def, call, false)
}

func buildTool(server string, def *mcp.Tool, call func(context.Context, *mcp.CallToolParams) (*mcp.CallToolResult, error), images bool) (tool.CoreTool, error) {
	schema, ok := def.InputSchema.(map[string]any)
	if !ok || schema["type"] != "object" {
		return nil, errors.New("expected an object input schema")
	}
	input, err := compileSchema(schema)
	if err != nil {
		return nil, err
	}
	var output *jsonschema.Resolved
	if def.OutputSchema != nil {
		output, err = compileSchema(def.OutputSchema)
		if err != nil {
			return nil, err
		}
	}
	desc := def.Description
	if len(desc) > 4096 {
		desc = strings.ToValidUTF8(desc[:4096], "") + "…"
	}
	return tool.Build(tool.Spec{
		Name: alias(server, def.Name), Description: desc, Schema: schema,
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, raw json.RawMessage, tc *tool.ToolContext) (tool.Result, error) {
			if len(raw) == 0 {
				raw = json.RawMessage("{}")
			}
			// Validate the same object that is serialized. Keep large integers exact.
			var args map[string]any
			if len(raw) > maxToolArgs || !valid(raw, input, &args) || args == nil {
				return tool.Errorf("MCP arguments do not match the advertised input schema"), nil
			}
			ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			if err := ctx.Err(); err != nil {
				return tool.Result{}, err
			}
			reply, err := call(ctx, &mcp.CallToolParams{Name: def.Name, Arguments: args})
			if err != nil {
				if ctx.Err() != nil {
					return tool.Result{}, ctx.Err()
				}
				return tool.Errorf("MCP call failed, outcome unknown. Check the result before retrying."), nil
			}
			if reply.NeedsInput() {
				return tool.Errorf("MCP requested additional input"), nil
			}
			text, err := render(reply, output, images)
			if err != nil {
				return tool.Errorf(err.Error()), nil
			}
			if images && !reply.IsError {
				var refs []string
				for _, block := range reply.Content {
					img, ok := block.(*mcp.ImageContent)
					if !ok {
						continue
					}
					if len(refs) == 4 {
						refs = append(refs, "[仅保留前 4 张工具图片]")
						break
					}
					label, err := agent.SaveToolImage(ctx, tc, img.MIMEType, img.Data)
					if err != nil {
						return tool.Errorf(err.Error()), nil
					}
					refs = append(refs, label)
				}
				if len(refs) > 0 {
					text = strings.Join(refs, "\n") + "\n" + text
				}
			}
			// Return the raw result. The global harness cap still bounds every
			// ordinary tool call, while observation wrappers need the complete
			// result before deciding how much preview to expose.
			result := tool.Text(text)
			result.IsError = reply.IsError
			return result, nil
		},
	}), nil
}

// The schema validator treats json.Number as a string. Decode exact integers
// on both paths so a valid ID above 2^53 doesn't change in transit.
func valid[T any](data []byte, schema *jsonschema.Resolved, dst *T) bool {
	tail, err := fastjson.Parse(data, dst, fastjson.UseUint64|fastjson.UseInt64)
	return err == nil && len(bytes.TrimSpace(tail)) == 0 && schema.Validate(*dst) == nil
}

func render(reply *mcp.CallToolResult, schema *jsonschema.Resolved, images bool) (string, error) {
	if !reply.IsError && schema != nil && reply.StructuredContent == nil {
		return "", errors.New("MCP result does not match the advertised output schema")
	}
	if reply.StructuredContent != nil {
		data, err := json.Marshal(reply.StructuredContent)
		if err != nil {
			return "", errors.New("invalid structured MCP result")
		}
		if !reply.IsError && schema != nil && !valid(data, schema, new(any)) {
			return "", errors.New("MCP result does not match the advertised output schema")
		}
		return string(data), nil
	}
	var text []string
	hasImage := false
	for _, block := range reply.Content {
		if b, ok := block.(*mcp.TextContent); ok {
			text = append(text, b.Text)
		} else if _, ok := block.(*mcp.ImageContent); ok && images {
			hasImage = true
		}
	}
	if len(text) == 0 && len(reply.Content) > 0 && !hasImage {
		return "", errors.New("MCP returned unsupported non-text content")
	}
	if len(text) == 0 && reply.IsError {
		return "MCP tool reported an error", nil
	}
	return strings.Join(text, "\n"), nil
}
