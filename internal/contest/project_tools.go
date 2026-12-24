package contest

import (
	"context"

	"github.com/Autumn-27/artex/internal/toolmcp"
	"github.com/Autumn-27/norma/tool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProjectTool binds one advertised method on this MCP session. The model
// supplies only its arguments, never a transport, credentials or wire method.
func (c *Client) ProjectTool(server string, def Tool, blocked func(any) string) (tool.CoreTool, error) {
	schema := &mcp.Tool{Name: def.Name, Description: def.Description, InputSchema: def.InputSchema}
	if def.OutputSchema != nil {
		schema.OutputSchema = def.OutputSchema
	}
	return toolmcp.Adapt("project_"+server, schema, c.token, func(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
		if reason := blocked(params.Arguments); reason != "" {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: reason}}}, nil
		}
		var result mcp.CallToolResult
		err := c.rpc(ctx, "tools/call", map[string]any{"name": def.Name, "arguments": params.Arguments}, &result)
		return &result, err
	})
}
