package contest

import (
	"context"
	"fmt"
	"slices"
	"strconv"
)

// Names advertised by tools/list, including capabilities with no local
// binding. This is not a list of tools callable by the model.
func (d Discovery) PlatformTools() []string {
	names := make([]string, 0, len(d.Tools))
	for _, t := range d.Tools {
		names = append(names, t.Name)
	}
	slices.Sort(names)
	return names
}

// Check never starts the scheduler or imports challenges. Only explicitly read-only
// directory methods with no required arguments are eligible for this probe.
func (c *Client) Check(ctx context.Context) (map[string]any, error) {
	d, err := c.Discover(ctx)
	if err != nil {
		return nil, err
	}
	report := map[string]any{"protocol": c.version, "tools": len(d.Tools), "platform_tools": d.PlatformTools()}
	mapped := map[string]string{}
	for k, v := range d.Mapping {
		mapped[k] = v.Tool
	}
	report["mapping"] = mapped
	for _, tool := range d.Tools {
		field, ok := map[string]string{"list_contests": "contests", "list_categories": "categories", "list_challenges": "challenges"}[tool.Name]
		if !ok || tool.Annotations["readOnlyHint"] != true || tool.Annotations["destructiveHint"] == true {
			continue
		}
		if req, ok := tool.InputSchema["required"].([]any); ok && len(req) > 0 {
			continue
		}
		// Exercise the same normalized directory calls available to Main.
		page, err := c.Catalog(ctx, field, nil)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", tool.Name, err)
		}
		report[field] = len(page.Items)
		if field == "challenges" {
			for k, v := range map[string]string{"total": page.Total, "page": page.Page, "total_pages": page.Pages} {
				if n, err := strconv.ParseInt(v, 10, 64); err == nil {
					report[k] = n
				}
			}
		}
	}
	return report, nil
}
