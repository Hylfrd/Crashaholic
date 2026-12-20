package contest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
)

type Challenge struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Category    string            `json:"category,omitempty"`
	Description string            `json:"description"`
	Hints       []string          `json:"hints,omitempty"`
	Attachments map[string][]byte `json:"attachments,omitempty"`
}

type Receipt struct {
	Status  string `json:"status"`
	ID      string `json:"id,omitempty"`
	Message string `json:"message,omitempty"`
}

func (c *Client) call(ctx context.Context, d Discovery, cap string, args map[string]string) (any, error) {
	binding, ok := d.Mapping[cap]
	if !ok {
		return nil, fmt.Errorf("MCP %s: %s", cap, d.Issues[cap])
	}
	var props map[string]any
	for _, tool := range d.Tools {
		if tool.Name == binding.Tool {
			props, _ = tool.InputSchema["properties"].(map[string]any)
			break
		}
	}
	input := map[string]any{}
	maps.Copy(input, binding.Fixed)
	for key, name := range binding.Params {
		value := args[key]
		if value == "" {
			return nil, fmt.Errorf("missing MCP argument %q", key)
		}
		schema, _ := props[name].(map[string]any)
		if schema["type"] == "integer" || schema["type"] == "number" {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("MCP argument %q must be an integer", key)
			}
			input[name] = n
		} else {
			input[name] = value
		}
	}
	var result struct {
		IsError           bool
		StructuredContent json.RawMessage
		Content           []struct{ Type, Text string }
	}
	if err := c.rpc(ctx, "tools/call", map[string]any{"name": binding.Tool, "arguments": input}, &result); err != nil {
		return nil, err
	}
	if result.IsError {
		return nil, fmt.Errorf("MCP %s tool returned an error", cap)
	}
	raw := result.StructuredContent
	if len(raw) == 0 && len(result.Content) == 1 && result.Content[0].Type == "text" {
		raw = []byte(result.Content[0].Text)
		if !json.Valid(raw) && (cap == "lookup" || cap == "submit") {
			return string(raw), nil
		}
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("MCP %s requires JSON content", cap)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var payload any
	if err := decoder.Decode(&payload); err != nil {
		return nil, fmt.Errorf("invalid MCP %s reply", cap)
	}
	if obj, ok := payload.(map[string]any); ok {
		if data, ok := obj["data"]; ok {
			return data, nil
		}
	}
	return payload, nil
}

func field(m map[string]any, keys ...string) string {
	for _, key := range keys {
		switch v := m[key].(type) {
		case string:
			return v
		case json.Number:
			return v.String()
		}
	}
	return ""
}

func items(payload any, keys ...string) ([]any, bool) {
	if obj, ok := payload.(map[string]any); ok {
		for _, key := range keys {
			if v, has := obj[key]; has {
				payload = v
				break
			}
		}
	}
	rows, ok := payload.([]any)
	return rows, ok
}

func hints(payload any) []string {
	rows, _ := items(payload, "hints", "items")
	var out []string
	for _, row := range rows {
		hint, _ := row.(string)
		if obj, ok := row.(map[string]any); ok {
			if obj["locked"] == true || obj["paid"] == true || obj["free"] == false || obj["unlocked"] == false {
				continue
			}
			if cost := field(obj, "cost", "price"); cost != "" && cost != "0" && obj["unlocked"] != true {
				continue
			}
			hint = field(obj, "content", "text", "hint", "description")
		}
		if strings.TrimSpace(hint) != "" {
			out = append(out, hint)
		}
	}
	return out
}

// Only materialize inline files. An arbitrary URL supplied by a challenge
// must never become a credentialed request by this client.
func attachments(obj map[string]any) (map[string][]byte, error) {
	raw := obj["attachments"]
	if raw == nil {
		raw = obj["files"]
	}
	if raw == nil {
		return nil, nil
	}
	out := map[string][]byte{}
	add := func(name string, entry any) error {
		if !filepath.IsLocal(name) || name == "." || strings.ContainsAny(name, "/\\:\x00") {
			return errors.New("invalid inline attachment name")
		}
		if _, ok := out[name]; ok {
			return errors.New("duplicate attachment name")
		}
		encoded, _ := entry.(string)
		if data, ok := entry.(map[string]any); ok {
			if text, ok := data["text"].(string); ok {
				out[name] = []byte(text)
				return nil
			}
			encoded = field(data, "base64", "data", "content_base64")
		}
		if encoded == "" {
			return errors.New("attachment requires inline text or base64")
		}
		content, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return errors.New("invalid inline attachment encoding")
		}
		out[name] = content
		return nil
	}
	switch files := raw.(type) {
	case []any:
		for _, entry := range files {
			file, _ := entry.(map[string]any)
			if err := add(field(file, "name", "filename"), entry); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for name, entry := range files {
			if err := add(name, entry); err != nil {
				return nil, err
			}
		}
	default:
		return nil, errors.New("invalid attachment list")
	}
	return out, nil
}

func (c *Client) Sync(ctx context.Context) ([]Challenge, error) {
	d, err := c.bindings(ctx)
	if err != nil {
		return nil, err
	}
	payload, err := c.call(ctx, d, "list", nil)
	if err != nil {
		return nil, err
	}
	rows, ok := items(payload, "challenges", "problems", "tasks", "items", "results")
	if !ok {
		return nil, errors.New("MCP list requires a challenge array")
	}
	seen := map[string]bool{}
	var out []Challenge
	var size int
	for _, row := range rows {
		obj, ok := row.(map[string]any)
		if !ok {
			return nil, errors.New("invalid MCP challenge")
		}
		id := field(obj, "id", "challenge_id", "problem_id", "task_id")
		if strings.TrimSpace(id) == "" || seen[id] {
			return nil, errors.New("empty or duplicate challenge id")
		}
		seen[id] = true
		args := map[string]string{"id": id}
		if _, ok := d.Mapping["detail"]; ok {
			detail, err := c.call(ctx, d, "detail", args)
			if err != nil {
				return nil, err
			}
			extra, ok := detail.(map[string]any)
			if !ok {
				return nil, errors.New("invalid MCP detail")
			}
			if key := field(extra, "id", "challenge_id", "problem_id", "task_id"); key != "" && key != id {
				return nil, errors.New("MCP challenge id mismatch")
			}
			maps.Copy(obj, extra)
		}
		item := Challenge{ID: id, Name: field(obj, "name", "title"), Category: field(obj, "category", "type"), Description: field(obj, "description", "statement", "body"), Hints: hints(obj)}
		if strings.TrimSpace(item.Name) == "" {
			return nil, errors.New("MCP challenge missing name")
		}
		if _, ok := d.Mapping["hints"]; ok {
			data, err := c.call(ctx, d, "hints", args)
			if err != nil {
				return nil, err
			}
			if _, ok := items(data, "hints", "items"); !ok {
				return nil, errors.New("invalid MCP hint list")
			}
			item.Hints = hints(data)
		}
		item.Attachments, err = attachments(obj)
		if err != nil {
			return nil, err
		}
		size += len(item.Description) + len(item.Name) + len(item.Category)
		for _, hint := range item.Hints {
			size += len(hint)
		}
		for _, file := range item.Attachments {
			size += len(file)
		}
		if size > 128<<20 {
			return nil, errors.New("MCP challenge batch exceeds 128 MiB")
		}
		out = append(out, item)
	}
	return out, nil
}

func (c *Client) Submit(ctx context.Context, externalID, flag, requestID string) (Receipt, error) {
	return c.receipt(ctx, "submit", map[string]string{"id": externalID, "flag": flag, "request_id": requestID})
}

func (c *Client) Lookup(ctx context.Context, externalID, requestID string) (Receipt, error) {
	return c.receipt(ctx, "lookup", map[string]string{"id": externalID, "request_id": requestID})
}

func (c *Client) receipt(ctx context.Context, cap string, args map[string]string) (Receipt, error) {
	r := Receipt{Status: "unknown"}
	d, err := c.bindings(ctx)
	if err != nil {
		return r, err
	}
	payload, err := c.call(ctx, d, cap, args)
	if err != nil {
		return r, err
	}
	status, _ := payload.(string)
	if obj, ok := payload.(map[string]any); ok {
		if id := field(obj, "challenge_id", "problem_id", "task_id"); id != "" && id != args["id"] {
			return r, errors.New("MCP receipt challenge mismatch")
		}
		if id := field(obj, "request_id", "idempotency_key"); id != "" && id != args["request_id"] {
			return r, errors.New("MCP receipt request mismatch")
		}
		r.ID = field(obj, "submission_id", "receipt_id", "id")
		r.Message = field(obj, "message", "detail")
		status = field(obj, "status", "verdict", "result")
		if accepted, ok := obj["accepted"].(bool); ok && status == "" {
			if accepted {
				status = "accepted"
			} else {
				status = "rejected"
			}
		}
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "accepted", "correct", "ac", "正确":
		r.Status = "accepted"
	case "rejected", "incorrect", "wrong", "wrong_answer", "wa", "错误":
		r.Status = "rejected"
	}
	return r, nil
}
