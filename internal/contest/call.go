package contest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// ContentBlock is the text-bearing subset of an MCP tool result needed by
// host-side read-only observers. Challenge sessions continue to use
// ProjectTool and never receive this raw caller.
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type ToolCallResult struct {
	Content           []ContentBlock `json:"content"`
	StructuredContent any            `json:"structuredContent,omitempty"`
	IsError           bool           `json:"isError,omitempty"`
}

// CallTool invokes one already-discovered MCP method on this reusable
// session. It is intended for host-side read-only observation, not for model
// turns; callers must enforce that policy before invoking it.
func (c *Client) CallTool(ctx context.Context, name string, arguments map[string]any) (*ToolCallResult, error) {
	if name == "" {
		return nil, errors.New("MCP tool name is empty")
	}
	if arguments == nil {
		arguments = map[string]any{}
	}
	var result ToolCallResult
	if err := c.rpc(ctx, "tools/call", map[string]any{"name": name, "arguments": arguments}, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Data decodes structuredContent when present, otherwise the first JSON text
// block. The returned values preserve JSON numbers.
func (r *ToolCallResult) Data() (any, error) {
	if r == nil {
		return nil, errors.New("empty MCP result")
	}
	if r.StructuredContent != nil {
		return r.StructuredContent, nil
	}
	for _, block := range r.Content {
		if block.Type != "text" || block.Text == "" {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(block.Text))
		decoder.UseNumber()
		var value any
		if decoder.Decode(&value) == nil {
			return value, nil
		}
	}
	return nil, errors.New("MCP result has no JSON data")
}
