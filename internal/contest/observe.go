package contest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
)

// Notice is untrusted public display data, not an instruction or an import.
type Notice struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

var ErrNoObservation = errors.New("比赛 MCP 没有可用的只读公开目录或公告接口")

const (
	maxNoticePages = 32
	maxNotices     = 2048
	maxNoticeBytes = 1 << 20
)

// Observe reads metadata only. A partial response must never replace the last
// good snapshot. The caller owns the schedule, change detection and storage.
func (c *Client) Observe(ctx context.Context) ([]Notice, error) {
	d, err := c.bindings(ctx)
	if err != nil {
		return nil, err
	}
	var list, ann Tool
	b := d.Mapping["list"]
	for _, t := range d.Tools {
		// A missing read-only declaration is insufficient for unattended reads.
		if t.Annotations["readOnlyHint"] != true {
			continue
		}
		if destructive, declared := t.Annotations["destructiveHint"]; declared && destructive != false {
			continue
		}
		if t.Name == b.Tool {
			// A description can match more than one capability. Never
			// poll a method also bound as a non-directory operation.
			if t.Name == d.Mapping["detail"].Tool || t.Name == d.Mapping["hints"].Tool ||
				t.Name == d.Mapping["lookup"].Tool || t.Name == d.Mapping["submit"].Tool {
				continue
			}
			list = t
			continue
		}
		switch t.Name {
		case "list_announcements", "list_notices", "get_announcements", "get_notices", "list_public_announcements", "list_public_notices":
			if ann.Name != "" {
				continue
			}
			if req, exists := t.InputSchema["required"]; exists {
				names, ok := req.([]any)
				if !ok || len(names) != 0 {
					continue
				}
			}
			if _, e := resolve("list", t, Binding{}); e == nil {
				ann = t
			}
		}
	}
	if ann.Name == "" && list.Name == "" {
		return nil, ErrNoObservation
	}
	out := []Notice{}
	bytesLeft := maxNoticeBytes - 2 // JSON array brackets
	for _, def := range []Tool{list, ann} {
		if def.Name == "" {
			continue
		}
		kind := "challenge"
		binding := b
		if def.Name == ann.Name {
			kind = "announcement"
			binding = Binding{Tool: def.Name}
		}
		props, _ := def.InputSchema["properties"].(map[string]any)
		_, canPage := props["page"]
		_, fixedPage := binding.Fixed["page"]
		seen := map[string]bool{}
		read := 0
		for page := 1; ; page++ {
			if page > maxNoticePages {
				return nil, errors.New("公开目录或公告超出分页上限")
			}
			args := map[string]any{}
			maps.Copy(args, binding.Fixed)
			if canPage && !fixedPage {
				args["page"] = page
			}
			// Pin the validated binding: a concurrent discovery must not swap
			// the method or its schema between this check and the call.
			dPage := Discovery{Mapping: map[string]Binding{kind: {Tool: def.Name, Fixed: args}}, Tools: []Tool{def}}
			payload, e := c.call(ctx, dPage, kind, nil)
			if e != nil {
				return nil, e
			}
			rows, ok := items(payload, "announcements", "notices", "items", "results")
			if kind == "challenge" {
				rows, ok = items(payload, "challenges", "problems", "tasks", "items", "results")
			}
			if !ok || len(rows) > maxNotices-len(out) || len(rows) > maxNotices-read {
				return nil, errors.New("公开目录或公告无效或过大")
			}
			read += len(rows)
			for _, row := range rows {
				if obj, ok := row.(map[string]any); ok {
					if obj["private"] == true || obj["public"] == false || obj["hidden"] == true || obj["is_public"] == false {
						continue
					}
					if vis := field(obj, "visibility"); vis != "" && !strings.EqualFold(vis, "public") {
						continue
					}
				}
				n, err := c.publicNotice(kind, row)
				if err != nil {
					return nil, err
				}
				if seen[n.ID] {
					return nil, errors.New("公开目录或公告包含重复编号")
				}
				seen[n.ID] = true
				// HTML, quotes and control characters can expand substantially
				// in JSON. A single row must still fit in a model-facing page.
				encoded, err := json.Marshal(n)
				if err != nil || len(encoded) > 24<<10 {
					return nil, errors.New("公开目录或公告单条记录过大")
				}
				bytesLeft -= len(encoded) + 1
				if bytesLeft < 0 {
					return nil, errors.New("公开目录或公告超出大小上限")
				}
				out = append(out, n)
			}
			more, err := hasNoticePage(payload, page, read)
			if err != nil {
				return nil, err
			}
			if !more {
				break
			}
			if !canPage || fixedPage || len(rows) == 0 {
				return nil, errors.New("公开目录或公告分页不完整")
			}
		}
	}
	return out, nil
}

func hasNoticePage(payload any, page, seen int) (bool, error) {
	obj, _ := payload.(map[string]any)
	if n := field(obj, "page"); n != "" && n != strconv.Itoa(page) {
		return false, errors.New("公开目录或公告页码不一致")
	}
	more := obj["has_more"] == true
	if n := field(obj, "total_pages"); n != "" {
		pages, err := strconv.Atoi(n)
		if err != nil || pages < 0 || pages > maxNoticePages || (pages < page && !(pages == 0 && seen == 0 && page == 1)) {
			return false, errors.New("公开目录或公告页数无效")
		}
		more = more || page < pages
	}
	if n := field(obj, "total"); n != "" {
		total, err := strconv.Atoi(n)
		if err != nil || total < seen || total > maxNotices {
			return false, errors.New("公开目录或公告记录数无效")
		}
		more = more || seen < total
	}
	return more, nil
}

func (c *Client) publicNotice(kind string, raw any) (Notice, error) {
	row, _ := raw.(map[string]any)
	n := Notice{Kind: kind, Title: field(row, "title", "name")}
	if kind == "challenge" {
		n.ID = field(row, "id", "challenge_id", "problem_id", "task_id")
		n.Summary = strings.TrimSpace(field(row, "category_name", "category", "type") + " " + field(row, "difficulty"))
	} else {
		n.ID = field(row, "id", "announcement_id", "notice_id")
		n.Summary = field(row, "summary", "message", "content", "text", "body")
		if s, ok := raw.(string); ok {
			n.Summary = s
		}
	}
	if c.token != "" && (strings.Contains(n.ID, c.token) || strings.Contains(n.Title, c.token) || strings.Contains(n.Summary, c.token)) {
		return Notice{}, errors.New("公开信息包含认证数据，已忽略本次快照")
	}
	n.ID = strings.TrimSpace(n.ID)
	n.Title = strings.TrimSpace(n.Title)
	n.Summary = strings.TrimSpace(n.Summary)
	if n.Kind == "announcement" {
		if n.Title == "" && n.Summary != "" {
			n.Title = "公告"
		}
		if n.ID == "" {
			n.ID = fmt.Sprintf("content-%x", sha256.Sum256([]byte(n.Title+"\x00"+n.Summary)))
		}
	}
	if n.ID == "" || len(n.ID) > 256 || n.Title == "" || len(n.Title) > 1024 || len(n.Summary) > 8192 {
		return Notice{}, errors.New("公开目录或公告缺少有效编号、标题或内容过长")
	}
	return n, nil
}
