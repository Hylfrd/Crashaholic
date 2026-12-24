package contest

import (
	"context"
	"errors"
	"slices"
)

type Tool struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"inputSchema"`
	OutputSchema map[string]any `json:"outputSchema,omitempty"`
	Annotations  map[string]any `json:"annotations,omitempty"`
}

// Discovery is only the MCP server's declared tool catalogue. Runtime assigns
// no capability names or field meanings to these tools.
type Discovery struct {
	Tools []Tool `json:"tools"`
}

func (d Discovery) PlatformTools() []string {
	names := make([]string, 0, len(d.Tools))
	for _, tool := range d.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// Discover refreshes the advertised tool schemas without calling any tool.
func (c *Client) Discover(ctx context.Context) (Discovery, error) {
	c.catalogMu.Lock()
	defer c.catalogMu.Unlock()
	out := Discovery{}
	args := map[string]any{}
	seen := map[string]bool{}
	for page := 0; ; page++ {
		if page >= 32 {
			return Discovery{}, errors.New("MCP tool pagination limit")
		}
		var result struct {
			Tools      []Tool
			NextCursor string
		}
		if err := c.rpc(ctx, "tools/list", args, &result); err != nil {
			return Discovery{}, err
		}
		if len(out.Tools)+len(result.Tools) > 2048 {
			return Discovery{}, errors.New("MCP tool count limit")
		}
		for _, tool := range result.Tools {
			if tool.Name == "" || len(tool.Name) > 256 || seen[tool.Name] {
				return Discovery{}, errors.New("MCP tool names are missing or duplicated")
			}
			if tool.InputSchema == nil {
				tool.InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			seen[tool.Name] = true
			out.Tools = append(out.Tools, tool)
		}
		if result.NextCursor == "" {
			break
		}
		if len(result.NextCursor) > 4096 {
			return Discovery{}, errors.New("MCP cursor is too long")
		}
		args = map[string]any{"cursor": result.NextCursor}
	}
	return out, nil
}
