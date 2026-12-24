package contest

import "context"

// Check verifies the MCP handshake and reports only the declared tool catalogue.
// It never invokes a platform method.
func (c *Client) Check(ctx context.Context) (map[string]any, error) {
	d, err := c.Discover(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"protocol": c.version, "tools": len(d.Tools), "platform_tools": d.PlatformTools(),
	}, nil
}
