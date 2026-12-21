package contest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func noticeClient(t *testing.T, tools []Tool, call func(string, map[string]any) any) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]string{"protocolVersion": "2025-06-18"}
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result = map[string]any{"tools": tools}
		case "tools/call":
			result = map[string]any{"structuredContent": call(req.Params.Name, req.Params.Arguments)}
		default:
			t.Errorf("unexpected method: %s", req.Method)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := OpenWithToken(t.Context(), Config{URL: srv.URL}, "fixture-credential")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func noticeTool(name string) Tool {
	return Tool{Name: name, Annotations: map[string]any{"readOnlyHint": true}, InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}
}

func TestObservePublicMetadata(t *testing.T) {
	list := noticeTool("catalog_v2")
	list.Description = "题目列表"
	list.InputSchema["properties"] = map[string]any{"page": map[string]any{"type": "integer"}}
	var calls atomic.Int32
	c := noticeClient(t, []Tool{list, noticeTool("list_announcements"), noticeTool("get_challenge"), noticeTool("read_attachment"), noticeTool("list_hints")}, func(name string, a map[string]any) any {
		calls.Add(1)
		switch name {
		case "catalog_v2":
			page := a["page"]
			if len(a) != 1 || (page != float64(1) && page != float64(2)) {
				t.Error("unexpected page arguments")
			}
			return map[string]any{"page": page, "total_pages": 2, "challenges": []any{map[string]any{"id": page, "name": "公开题名", "category": "分类", "description": "not public metadata", "attachments": []string{"ignored"}}}}
		case "list_announcements":
			if len(a) != 0 {
				t.Error("unexpected arguments")
			}
			return map[string]any{"data": map[string]any{"announcements": []any{map[string]any{"id": "1", "title": "通知", "message": "公开内容"}}}}
		default:
			t.Errorf("unexpected method %s", name)
			return nil
		}
	})
	got, err := c.Observe(t.Context())
	if err != nil || calls.Load() != 3 || len(got) != 3 || got[0] != (Notice{"challenge", "1", "公开题名", "分类"}) || got[1].ID != "2" || got[2] != (Notice{"announcement", "1", "通知", "公开内容"}) {
		t.Fatalf("snapshot: %+v err=%v", got, err)
	}
}

func TestObserveUnsupportedOrNoticesOnly(t *testing.T) {
	missing := noticeTool("list_challenges")
	missing.Annotations = nil
	required := noticeTool("list_announcements")
	required.InputSchema["required"] = []string{"team"}
	mutating := noticeTool("get_announcements")
	mutating.Annotations["destructiveHint"] = true
	unsafe := []Tool{missing, required, mutating, noticeTool("list_private_notices")}
	c := noticeClient(t, unsafe, func(name string, _ map[string]any) any { t.Errorf("unexpected call to %s", name); return nil })
	if got, err := c.Observe(t.Context()); err != ErrNoObservation || got != nil {
		t.Fatal("should report no public feed")
	}
	other := noticeClient(t, append(unsafe, noticeTool("list_notices")), func(name string, _ map[string]any) any {
		if name != "list_notices" {
			t.Error("bad method", name)
		}
		return []any{"今日开放", map[string]any{"visibility": "private", "text": "ignore"}}
	})
	first, err := other.Observe(t.Context())
	if err != nil || len(first) != 1 || first[0].ID == "" || first[0].Summary != "今日开放" {
		t.Fatal(first, err)
	}
	again, err := other.Observe(t.Context())
	if err != nil || len(again) != 1 || first[0] != again[0] {
		t.Fatal("unstable ID for a notice without an explicit ID")
	}
}

func TestObserveNoPartialSnapshot(t *testing.T) {
	heavy := noticeClient(t, []Tool{noticeTool("list_announcements")}, func(string, map[string]any) any {
		return []string{strings.Repeat("<", 8192)}
	})
	if got, err := heavy.Observe(t.Context()); err == nil || got != nil {
		t.Fatal("encoded notice exceeds the size of a reply page")
	}
	list := noticeTool("list_challenges")
	list.InputSchema["properties"] = map[string]any{"page": map[string]any{"type": "integer"}}
	for _, bad := range []any{
		map[string]any{"id": "2", "name": "fixture-credential"},
		map[string]any{"id": "1", "name": "repeated"},
		map[string]any{"id": "2", "name": strings.Repeat("x", 1200)},
		map[string]any{"id": "2"},
	} {
		c := noticeClient(t, []Tool{list}, func(_ string, a map[string]any) any {
			row := bad
			if a["page"] == float64(1) {
				row = map[string]any{"id": "1", "name": "first"}
			}
			return map[string]any{"total": 2, "items": []any{row}}
		})
		if got, err := c.Observe(t.Context()); err == nil || got != nil || strings.Contains(err.Error(), "fixture-credential") {
			t.Fatal("expected sanitized error and no partial result")
		}
	}
}
