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
	"reflect"
	"slices"
	"strconv"
	"strings"
)

type Challenge struct {
	Manifest    Manifest          `json:"manifest"`
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Category    string            `json:"category,omitempty"`
	Description string            `json:"description"`
	Hints       []string          `json:"hints,omitempty"`
	Attachments map[string][]byte `json:"attachments,omitempty"`
}

type Receipt struct {
	Status     string `json:"status"`
	ID         string `json:"id,omitempty"`
	Message    string `json:"message,omitempty"`
	Unresolved string `json:"unresolved,omitempty"`
	Feedback   string `json:"feedback,omitempty"`
	ReviewedBy string `json:"reviewed_by,omitempty"`
	Evidence   string `json:"evidence,omitempty"`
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
	if obj, ok := payload.(map[string]any); ok && cap != "submit" && cap != "lookup" && cap != "detail" {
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

// A detail response may keep its files next to the challenge rather than
// inside it. Never treat a conflicting manifest as an empty file list.
type detailEnvelope struct {
	manifest Manifest
	body     map[string]any
	files    any
	hints    []string
}

func detailFields(obj map[string]any, id string) (*detailEnvelope, error) {
	parts := []map[string]any{obj}
	for _, key := range []string{"data", "challenge"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		inner, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid MCP detail: %s", key)
		}
		obj = inner
		parts = append(parts, obj)
	}
	out := &detailEnvelope{body: obj, manifest: Manifest{Environment: environment(parts), Files: []FileState{}}}
	fileCount := 0
	for _, part := range parts {
		if key := field(part, "challenge_id", "problem_id", "task_id"); key != "" && key != id {
			return nil, errors.New("MCP challenge id mismatch")
		}
		for _, k := range []string{"attachments", "files", "file_list", "attachment_list"} {
			raw, exists := part[k]
			if !exists {
				continue
			}
			switch v := raw.(type) {
			case []any:
				fileCount = len(v)
			case map[string]any:
				fileCount = len(v)
			default:
				return nil, errors.New("附件清单格式无效")
			}
			if out.files != nil && !reflect.DeepEqual(out.files, raw) {
				return nil, errors.New("题目包含不一致的附件清单")
			}
			out.files = raw
			out.manifest.Known = true
		}
		out.hints = mergeHints(out.hints, hints(part))
	}
	for _, part := range parts {
		for _, k := range []string{"has_attachments", "has_files"} {
			if has, ok := part[k].(bool); ok {
				if has != (fileCount > 0) {
					return nil, errors.New("附件清单与平台声明不符")
				}
				out.manifest.Known = true
			}
		}
		if n := field(part, "attachment_count", "attachments_count", "file_count", "files_count"); n != "" {
			out.manifest.Known = true
			count, err := strconv.Atoi(n)
			if err != nil || count != fileCount {
				return nil, errors.New("附件清单与平台声明数量不符")
			}
		}
	}
	return out, nil
}

func mergeHints(dst, src []string) []string {
	for _, hint := range src {
		if !slices.Contains(dst, hint) {
			dst = append(dst, hint)
		}
	}
	return dst
}

// Prefer inline files. A missing reference is recorded separately from a verified file.
func (c *Client) attachments(ctx context.Context, d Discovery, id string, raw any, manifest *Manifest, uploads map[string][]byte) (map[string][]byte, error) {
	if raw == nil {
		return nil, nil
	}
	out := map[string][]byte{}
	total := 0
	resolve := func(name string, entry any) ([]byte, error) {
		meta, _ := entry.(map[string]any)
		data := meta
		encoded, _ := entry.(string)
		if meta != nil {
			if ref := field(meta, "challenge_id"); ref != "" && ref != id {
				return nil, errors.New("附件所属题号不符")
			}
			if actual := field(meta, "filename", "file_name", "name"); actual != "" && actual != name {
				return nil, errors.New("附件名称与清单不符")
			}
			normalizeEncoding(data)
			if !inline(data) {
				if b, ok := uploads[name]; ok {
					return b, nil
				}
				if data["inline_readable"] == false || (data["inline_readable"] == nil && data["download_url"] != nil && data["requires_auth"] == false) {
					return c.publicFile(ctx, meta, (128<<20)-total)
				}
				var err error
				data, err = c.attachmentContent(ctx, d, id, name, data)
				if err != nil {
					return nil, err
				}
				if !inline(data) {
					b, err := c.publicFile(ctx, data, (128<<20)-total)
					if err != nil {
						return nil, err
					}
					return b, verifyAttachment(name, data, b)
				}
			}
			if text, ok := data["text"].(string); ok {
				b := []byte(text)
				return b, verifyAttachment(name, data, b)
			}
			encoded = field(data, "base64", "data", "content_base64")
		}
		if encoded == "" {
			return nil, errors.New("只有引用，未提供文件")
		}
		b, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, errors.New("附件编码无效")
		}
		return b, verifyAttachment(name, data, b)
	}
	seen := map[string]bool{}
	add := func(name string, entry any) error {
		if !filepath.IsLocal(name) || name == "." || strings.ContainsAny(name, "/\\:\x00\r\n") || len(name) > 255 {
			return errors.New("附件名称无效")
		}
		key := strings.ToLower(name)
		if seen[key] || len(seen) >= 128 {
			return errors.New("附件名称重复或清单超限")
		}
		seen[key] = true
		meta, _ := entry.(map[string]any)
		optional := meta["optional"] == true && meta["required"] != true || meta["required"] == false
		b, err := resolve(name, entry)
		total += len(b)
		if total > 128<<20 {
			return errors.New("附件总量超过限制")
		}
		if err == nil {
			err = verifyAttachment(name, meta, b)
		}
		if err == nil && len(b) == 0 && field(meta, "size_bytes") != "0" {
			err = errors.New("附件为空")
		}
		if err == nil {
			out[name] = b
		}
		manifest.record(name, optional, out[name], err)
		return ctx.Err()
	}
	switch files := raw.(type) {
	case []any:
		for _, entry := range files {
			file, _ := entry.(map[string]any)
			if err := add(field(file, "filename", "file_name", "name"), entry); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(files)) {
			if err := add(name, files[name]); err != nil {
				return nil, err
			}
		}
	default:
		return nil, errors.New("invalid attachment list")
	}
	return out, nil
}

// VerifyTarget checks identity only. Binding a receipt must never download
// files, replace a manual snapshot or infer a remote ID from a title.
func (c *Client) VerifyTarget(ctx context.Context, id, name string) error {
	d, err := c.bindings(ctx)
	if err != nil {
		return err
	}
	if _, ok := d.Mapping["submit"]; !ok {
		return errors.New("当前服务未识别到提交接口")
	}
	payload, err := c.call(ctx, d, "detail", map[string]string{"id": id})
	if err != nil {
		return err
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return errors.New("平台题目详情格式无法核对")
	}
	for _, key := range []string{"data", "challenge"} {
		if inner, ok := obj[key].(map[string]any); ok {
			obj = inner
		}
	}
	if field(obj, "id", "challenge_id", "problem_id", "task_id") != id || strings.TrimSpace(field(obj, "name", "title")) != strings.TrimSpace(name) {
		return errors.New("平台题号或题名与本地不一致，未关联、未提交")
	}
	return nil
}

// ChallengeByID reads one explicitly chosen challenge. Never turn a catalog
// listing into an implicit batch of local work.
func (c *Client) ChallengeByID(ctx context.Context, id string) (Challenge, error) {
	return c.ReadMaterials(ctx, id, nil)
}

// ReadMaterials only accepts the user's in-memory files; names never open paths.
func (c *Client) ReadMaterials(ctx context.Context, id string, uploads map[string][]byte) (Challenge, error) {
	var item Challenge
	d, err := c.bindings(ctx)
	if err != nil {
		return item, err
	}
	if _, ok := d.Mapping["detail"]; !ok {
		return item, errors.New("比赛服务没有可用的单题详情接口")
	}
	args := map[string]string{"id": id}
	payload, err := c.call(ctx, d, "detail", args)
	if err != nil {
		return item, err
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return item, errors.New("invalid MCP detail")
	}
	detail, err := detailFields(obj, id)
	if err != nil {
		return item, err
	}
	obj = detail.body
	if key := field(obj, "id", "challenge_id", "problem_id", "task_id"); key != "" && key != id {
		return item, errors.New("MCP challenge id mismatch")
	}
	item = Challenge{ID: id, Name: field(obj, "name", "title"), Category: field(obj, "category_name", "category", "type"), Description: field(obj, "description", "statement", "body")}
	item.Manifest = detail.manifest
	item.Hints = detail.hints
	if strings.TrimSpace(item.Name) == "" {
		return item, errors.New("MCP challenge missing name")
	}
	item.Attachments, err = c.attachments(ctx, d, id, detail.files, &item.Manifest, uploads)
	if err != nil {
		return item, err
	}
	if missing := item.Manifest.Missing(); len(missing) > 0 {
		return item, &PendingMaterials{Missing: missing}
	}
	if strings.TrimSpace(item.Description) == "" && len(item.Attachments) == 0 {
		return item, errors.New("平台未提供题面或附件")
	}
	if _, ok := d.Mapping["hints"]; ok {
		data, err := c.call(ctx, d, "hints", args)
		if err != nil {
			return item, err
		}
		if _, ok := items(data, "hints", "items"); !ok {
			return item, errors.New("invalid MCP hint list")
		}
		item.Hints = mergeHints(item.Hints, hints(data))
	}
	return item, nil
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
	r, err = parseReceipt(payload, args)
	if err != nil {
		return r, err
	}
	if c.token != "" {
		r.Feedback = strings.ReplaceAll(r.Feedback, c.token, "[redacted]")
		r.Message = strings.ReplaceAll(r.Message, c.token, "[redacted]")
		r.ID = strings.ReplaceAll(r.ID, c.token, "[redacted]")
	}
	return r, nil
}

// A successful RPC is not a verdict. Keep both envelope and data so IDs
// and contradictory verdicts cannot be lost during unwrapping.
func parseReceipt(payload any, args map[string]string) (Receipt, error) {
	r := Receipt{Status: "unknown"}
	var verdict string
	record := func(v string) {
		if v == "" {
			return
		}
		if verdict != "" && verdict != v {
			r.Unresolved = "平台回执字段冲突"
		}
		verdict = v
	}
	parts := []any{payload}
	if envelope, ok := payload.(map[string]any); ok && envelope["data"] != nil {
		parts = append(parts, envelope["data"])
	}
	for _, part := range parts {
		if s, ok := part.(string); ok {
			record(verdictCode(s))
			r.Message = s
			continue
		}
		obj, ok := part.(map[string]any)
		if !ok {
			continue
		}
		if id := field(obj, "challenge_id", "problem_id", "task_id"); id != "" && id != args["id"] {
			return r, errors.New("MCP receipt challenge mismatch")
		}
		if id := field(obj, "request_id", "idempotency_key"); id != "" && id != args["request_id"] {
			return r, errors.New("MCP receipt request mismatch")
		}
		if id := field(obj, "submission_id", "receipt_id", "id"); id != "" {
			r.ID = id
		}
		if msg := field(obj, "message", "detail"); msg != "" {
			r.Message = msg
		}
		for _, k := range []string{"status", "verdict", "result"} {
			code := field(obj, k)
			switch strings.ToLower(strings.TrimSpace(code)) {
			case "pending", "queued", "processing", "judging", "unknown", "error", "timeout":
				r.Unresolved = "平台尚无明确判定"
			default:
				record(verdictCode(code))
			}
		}
		for _, k := range []string{"accepted", "correct", "is_correct"} {
			if value, ok := obj[k].(bool); ok {
				if value {
					record("accepted")
				} else {
					record("rejected")
				}
			}
		}
	}
	if len(r.Message) > 4096 {
		r.Message = ""
	}
	if len(r.ID) > 256 {
		r.ID = ""
	}
	if r.Unresolved == "" && verdict != "" {
		r.Status = verdict
	} else if r.Unresolved == "" {
		// Unknown schemas are data for Main, never guessed from prose.
		if s, ok := payload.(string); ok {
			r.Feedback = s
		} else if raw, err := json.Marshal(payload); err == nil {
			r.Feedback = string(raw)
		}
		if len(r.Feedback) > 4096 {
			r.Feedback = ""
			r.Unresolved = "平台回执过长，未自动判定"
		}
	}
	return r, nil
}

func verdictCode(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "accepted", "correct", "ac", "正确":
		return "accepted"
	case "rejected", "incorrect", "wrong", "wrong_answer", "wa", "错误":
		return "rejected"
	}
	return ""
}

// Older versions persisted only the platform message. A local transport
// failure or contradictory verdict is not evidence for a model decision.
func ReviewableReceipt(raw string) (Receipt, bool) {
	var r Receipt
	if json.Unmarshal([]byte(raw), &r) != nil || r.Status != "unknown" || r.Unresolved != "" {
		return Receipt{}, false
	}
	if r.Feedback == "" && r.Message != "提交结果未知，等待回查" {
		r.Feedback = r.Message
	}
	return r, len(r.Feedback) <= 4096 && strings.TrimSpace(r.Feedback) != ""
}
