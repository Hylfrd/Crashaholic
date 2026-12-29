package contest

import (
	"context"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/toolmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProjectTool binds one advertised method on this MCP session. The model
// supplies only its arguments, never a transport, credentials or wire method.
func (c *Client) ProjectTool(server string, def Tool) (tool.CoreTool, error) {
	schema := &mcp.Tool{Name: def.Name, Description: def.Description, InputSchema: def.InputSchema}
	if def.OutputSchema != nil {
		schema.OutputSchema = def.OutputSchema
	}
	return toolmcp.Adapt("project_"+server, schema, func(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
		var result mcp.CallToolResult
		err := c.rpc(ctx, "tools/call", map[string]any{"name": def.Name, "arguments": params.Arguments}, &result)
		return &result, err
	})
}
