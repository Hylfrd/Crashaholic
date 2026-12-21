package contest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type Tool struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"inputSchema"`
	OutputSchema map[string]any `json:"outputSchema,omitempty"`
	Annotations  map[string]any `json:"annotations,omitempty"`
}

// Params maps canonical keys (id, flag, request_id) to MCP argument names.
type Binding struct {
	Tool   string            `json:"tool" toml:"tool"`
	Params map[string]string `json:"params,omitempty" toml:"params,omitempty"`
	Fixed  map[string]any    `json:"fixed,omitempty" toml:"fixed,omitempty"`
}

// Discovery.Mapping requires "list" for Sync and "submit" for Submit.
// "detail", "hints" and "lookup" are optional, independent capabilities.
type Discovery struct {
	Tools   []Tool             `json:"tools"`
	Mapping map[string]Binding `json:"mapping"`
	Issues  map[string]string  `json:"issues"`
}

var capabilities = []string{"list", "detail", "hints", "submit", "lookup"}

// A description can identify a role even when the platform uses opaque names.
var aliases = map[string][]string{
	"list":   {"listchallenges", "getchallenges", "listproblems", "getproblems", "listtasks", "listquestions", "题目列表", "所有题目", "赛题列表"},
	"detail": {"getchallenge", "challengedetail", "getproblem", "problemdetail", "gettask", "getquestion", "题目详情", "赛题详情", "获取题面"},
	"hints":  {"freehints", "freehint", "publichints", "publichint", "unlockedhints", "免费提示", "公开提示", "已解锁提示"},
	"submit": {"submitflag", "submitanswer", "提交flag", "提交答案"},
	"lookup": {"submissionstatus", "lookupsubmission", "getsubmission", "checksubmission", "查询提交", "提交状态", "提交回执"},
}

var params = map[string][]string{
	"id":         {"id", "challengeid", "problemid", "taskid", "questionid", "challenge", "problem", "cid", "题目编号"},
	"flag":       {"flag", "answer", "candidate", "答案"},
	"request_id": {"requestid", "idempotencykey", "submissionid", "请求编号"},
}

func normalized(s string) string {
	return strings.NewReplacer("_", "", "-", "", " ", "", ".", "", "/", "").Replace(strings.ToLower(s))
}

func has(s string, candidates ...string) bool {
	for _, v := range candidates {
		if strings.Contains(s, v) {
			return true
		}
	}
	return false
}

func matches(cap string, t Tool) bool {
	text := normalized(t.Name + " " + t.Description)
	// A get_challenge_hint method is not the challenge-detail method.
	if cap == "detail" && (has(text, aliases["list"]...) || has(normalized(t.Name), "hint", "提示", "submission", "submit", "提交")) {
		return false
	}
	if cap == "submit" && has(text, aliases["lookup"]...) {
		return false
	}
	if cap == "hints" && t.Annotations["readOnlyHint"] == true && has(text, "listhints", "gethints", "challengehints", "获取提示", "查看提示") {
		return true
	}
	return has(text, aliases[cap]...)
}

func resolve(cap string, t Tool, b Binding) (Binding, error) {
	read := cap != "submit"
	ro, declared := t.Annotations["readOnlyHint"].(bool)
	if (declared && ro != read) || (read && t.Annotations["destructiveHint"] == true) {
		return Binding{}, errors.New("tool side effects conflict with role")
	}
	label := normalized(t.Name + " " + t.Description)
	if read && (has(label, "delete", "purchase", "buy", "redeem", "consumecredit", "unlockhint", "扣分", "扣费", "消耗积分", "购买", "付费", "解锁提示并") || has(normalized(t.Name), "submitflag", "submitanswer", "提交答案", "提交flag")) {
		return Binding{}, errors.New("potentially paid or mutating read")
	}
	if cap == "hints" && has(label, "costs", "paidhint", "spendpoints", "deduct", "计费", "花费", "扣除") {
		return Binding{}, errors.New("potentially paid hint")
	}
	if t.InputSchema["type"] != "object" {
		return Binding{}, errors.New("expected object schema")
	}
	props, _ := t.InputSchema["properties"].(map[string]any)
	names := map[string]string{}
	used := map[string]bool{}
	for key := range b.Fixed {
		if _, ok := props[key]; !ok {
			return Binding{}, fmt.Errorf("unknown fixed argument %q", key)
		}
		if read && has(normalized(key), "purchase", "unlock", "redeem", "spend", "buy") && b.Fixed[key] != false {
			return Binding{}, errors.New("mutating read argument")
		}
		used[key] = true
	}
	required := map[string][]string{"detail": {"id"}, "hints": {"id"}, "submit": {"id", "flag"}, "lookup": {"request_id"}}
	allowed := map[string][]string{"detail": {"id"}, "hints": {"id"}, "submit": {"id", "flag", "request_id"}, "lookup": {"id", "request_id"}}
	for key := range b.Params {
		if !slices.Contains(allowed[cap], key) {
			return Binding{}, fmt.Errorf("unsupported parameter %q", key)
		}
	}
	for _, key := range allowed[cap] {
		name := b.Params[key]
		if name == "" {
			for prop := range props {
				if !used[prop] && slices.Contains(params[key], normalized(prop)) {
					if name != "" {
						return Binding{}, fmt.Errorf("ambiguous %s argument", key)
					}
					name = prop
				}
			}
		}
		if name == "" && !slices.Contains(required[cap], key) {
			continue
		}
		if _, ok := props[name]; !ok || used[name] {
			return Binding{}, fmt.Errorf("cannot map %s", key)
		}
		if schema, ok := props[name].(map[string]any); ok {
			if kind, ok := schema["type"].(string); ok && kind != "string" && !(key != "flag" && (kind == "number" || kind == "integer")) {
				return Binding{}, fmt.Errorf("incompatible %s argument type", key)
			}
		}
		used[name] = true
		names[key] = name
	}
	if arr, ok := t.InputSchema["required"].([]any); ok {
		for _, v := range arr {
			name, _ := v.(string)
			if !used[name] {
				return Binding{}, fmt.Errorf("unmapped required argument %q", name)
			}
		}
	}
	return Binding{Tool: t.Name, Params: names, Fixed: b.Fixed}, nil
}

// Discover refreshes the cached catalog without running a competition tool.
func (c *Client) Discover(ctx context.Context) (Discovery, error) {
	c.catalogMu.Lock()
	defer c.catalogMu.Unlock()
	c.catalog = nil
	d := Discovery{Mapping: map[string]Binding{}, Issues: map[string]string{}}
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
		if len(d.Tools)+len(result.Tools) > 2048 {
			return Discovery{}, errors.New("MCP tool count limit")
		}
		for _, tool := range result.Tools {
			if c.token != "" {
				data, _ := json.Marshal(tool)
				if strings.Contains(string(data), c.token) {
					return Discovery{}, errors.New("MCP metadata contained credentials")
				}
			}
			if tool.Name == "" || seen[tool.Name] {
				return Discovery{}, errors.New("empty or duplicate MCP tool name")
			}
			seen[tool.Name] = true
			d.Tools = append(d.Tools, tool)
		}
		if result.NextCursor == "" {
			break
		}
		args["cursor"] = result.NextCursor
	}
	for key := range c.cfg.Mapping {
		if !slices.Contains(capabilities, key) {
			return Discovery{}, fmt.Errorf("unknown capability %q", key)
		}
	}
	for _, cap := range capabilities {
		binding, explicit := c.cfg.Mapping[cap]
		matchesFound := 0
		for _, tool := range d.Tools {
			if (explicit && tool.Name != binding.Tool) || (!explicit && !matches(cap, tool)) {
				continue
			}
			candidate, err := resolve(cap, tool, binding)
			if err != nil {
				d.Issues[cap] = err.Error()
				continue
			}
			matchesFound++
			d.Mapping[cap] = candidate
		}
		switch matchesFound {
		case 0:
			if d.Issues[cap] == "" {
				d.Issues[cap] = "no compatible tool"
			}
		case 1:
			delete(d.Issues, cap)
		default:
			delete(d.Mapping, cap)
			d.Issues[cap] = "ambiguous tools; configure an explicit mapping"
		}
	}
	c.catalog = &d
	return d, nil
}

func (c *Client) bindings(ctx context.Context) (Discovery, error) {
	c.catalogMu.Lock()
	d := c.catalog
	c.catalogMu.Unlock()
	if d == nil {
		return c.Discover(ctx)
	}
	return *d, nil
}
