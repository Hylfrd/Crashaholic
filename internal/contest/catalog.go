package contest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
)

// A directory entry is metadata only. It cannot carry file bytes, endpoints,
// access credentials or executable instructions into the project.
type Entry struct {
	ID         string `json:"external_id"`
	Name       string `json:"name"`
	Category   string `json:"category,omitempty"`
	Difficulty string `json:"difficulty,omitempty"`
}
type Page struct {
	Items []Entry `json:"items"`
	Page  string  `json:"page,omitempty"`
	Pages string  `json:"total_pages,omitempty"`
	Total string  `json:"total,omitempty"`
}

// Catalog resolves the configured list binding, including opaque tool names.
// Optional filters are sent only if advertised by this server.
func (c *Client) Catalog(ctx context.Context, kind string, filters map[string]string) (Page, error) {
	var page Page
	d, err := c.bindings(ctx)
	if err != nil {
		return page, err
	}
	var b Binding
	switch kind {
	case "challenges":
		var ok bool
		b, ok = d.Mapping["list"]
		if !ok {
			return page, fmt.Errorf("题目目录不可用: %s", d.Issues["list"])
		}
	case "categories", "contests":
		b.Tool = "list_" + kind
	default:
		return page, errors.New("unknown directory")
	}
	var def Tool
	for _, t := range d.Tools {
		if t.Name == b.Tool {
			def = t
			break
		}
	}
	if def.Name == "" || def.Annotations["destructiveHint"] == true || def.Annotations["readOnlyHint"] == false ||
		(kind != "challenges" && def.Annotations["readOnlyHint"] != true) {
		return page, errors.New("该平台没有可用的只读目录接口")
	}
	props, _ := def.InputSchema["properties"].(map[string]any)
	fixed := map[string]any{}
	maps.Copy(fixed, b.Fixed)
	for name, value := range filters {
		if value == "" {
			continue
		}
		if _, ok := fixed[name]; ok {
			return page, fmt.Errorf("参数 %s 由配置指定", name)
		}
		if _, ok := props[name]; !ok {
			return page, fmt.Errorf("目录接口不支持 %s 参数", name)
		}
		switch name {
		case "page", "limit":
			n, e := strconv.Atoi(value)
			if e != nil || n < 1 || name == "limit" && n > 50 {
				return page, errors.New("分页参数无效")
			}
			fixed[name] = n
		case "difficulty", "search", "category_id", "sort":
			if len(value) > 256 {
				return page, errors.New("目录筛选条件过长")
			}
			fixed[name] = value
		default:
			return page, errors.New("不支持的筛选参数")
		}
	}
	b.Fixed = fixed
	payload, e := c.call(ctx, Discovery{Mapping: map[string]Binding{"list": b}, Tools: []Tool{def}}, "list", nil)
	if e != nil {
		return page, e
	}
	rows, ok := items(payload, kind, "problems", "tasks", "items", "results")
	if !ok {
		return page, errors.New("平台没有返回有效目录")
	}
	if obj, ok := payload.(map[string]any); ok {
		page.Page = field(obj, "page")
		page.Pages = field(obj, "total_pages")
		page.Total = field(obj, "total")
	}
	page.Items = []Entry{}
	for _, raw := range rows {
		o, _ := raw.(map[string]any)
		id := strings.TrimSpace(field(o, "id", "challenge_id", "problem_id", "task_id", "contest_id", "category_id"))
		name := field(o, "name", "title")
		if id == "" || len(id) > 256 || name == "" {
			return Page{}, errors.New("目录缺少有效 ID 或名称")
		}
		page.Items = append(page.Items, Entry{ID: id, Name: name, Category: field(o, "category_name", "category", "type"), Difficulty: field(o, "difficulty")})
	}
	return page, nil
}
