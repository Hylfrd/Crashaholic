package test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

// Start with no local conversations. Only a genuinely different public
// snapshot should reach the model; outages are not empty directories.
func TestPlatformWatchIdleProject(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var m struct {
			ID     int
			Method string
			Params struct{ Name string }
		}
		if err := json.NewDecoder(req.Body).Decode(&m); err != nil {
			t.Error(err)
			return
		}
		var result any
		switch m.Method {
		case "initialize":
			result = map[string]string{"protocolVersion": "2025-06-18"}
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result = map[string]any{"tools": []contest.Tool{
				{Name: "list_announcements", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}, Annotations: map[string]any{"readOnlyHint": true}},
				{Name: "not_a_read", InputSchema: map[string]any{"type": "object"}},
			}}
		case "tools/call":
			if m.Params.Name != "list_announcements" {
				t.Error(m.Params.Name)
				return
			}
			n := calls.Add(1)
			if n == 3 || n == 4 {
				http.Error(w, "fixture", 503)
				return
			}
			title := "first"
			if n >= 6 {
				title = "changed"
			}
			result = map[string]any{"structuredContent": map[string]any{"announcements": []any{map[string]string{"id": "A", "title": title}}}}
		default:
			t.Error(m.Method)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}))
	defer srv.Close()
	cfg, err := settings.Load(t.TempDir())
	check(t, err)
	cfg.Limits.Poll = 1
	cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
	cfg.Servers["notices"] = contest.Config{URL: srv.URL}
	p, err := project.Create(cfg.Root, "watch", "auto")
	check(t, err)
	defer p.Close()
	summaries := make(chan string, 10)
	run := func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		if v.Role != "main" || len(v.Tools) != 1 || v.Tools[0].Name() != "platform_updates" || v.Inbox != nil {
			return "", fmt.Errorf("unexpected digest permissions")
		}
		res, e := v.Tools[0].Call(ctx, json.RawMessage("{}"), nil)
		if e != nil {
			return "", e
		}
		summaries <- res.Flatten()
		return "notice", nil
	}
	r, err := rt.OpenPaused(t.Context(), p, cfg, run)
	check(t, err)
	defer func() { r.Close() }()
	start := time.Now().Add(1200 * time.Millisecond)
	check(t, r.Configure("notices", start.Format(time.RFC3339Nano), start.Add(time.Minute).Format(time.RFC3339Nano), nil))
	check(t, r.PauseFromUI(false))
	select {
	case <-summaries:
		t.Fatal("early digest")
	case <-time.After(200 * time.Millisecond):
	}
	if calls.Load() != 0 {
		t.Fatal("pre-schedule read")
	}
	wait := func(want string) {
		t.Helper()
		select {
		case got := <-summaries:
			if !strings.Contains(got, want) {
				t.Fatalf("wanted %s: %s", want, got)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s digest, reads=%d", want, calls.Load())
		}
	}
	wait("first")
	wait("changed")
	check(t, r.PauseFromUI(true))
	n := calls.Load()
	var count int
	for k, want := range map[string]int{"platform_update": 2, "platform_error": 1, "platform_recovered": 1} {
		check(t, p.DB.QueryRow("SELECT count(*) FROM events WHERE kind=?", k).Scan(&count))
		if count != want {
			t.Fatalf("event %s count %d", k, count)
		}
	}
	if cs, e := p.Challenges(); e != nil || len(cs) != 0 {
		t.Fatal("directory read created a conversation")
	}
	r.Close()
	r, err = rt.OpenPaused(t.Context(), p, cfg, run)
	check(t, err)
	check(t, r.PauseFromUI(false))
	until := time.Now().Add(4 * time.Second)
	for calls.Load() <= n && time.Now().Before(until) {
		time.Sleep(20 * time.Millisecond)
	}
	if calls.Load() <= n {
		t.Fatal("watch did not resume")
	}
	select {
	case <-summaries:
		t.Fatal("unchanged snapshot replayed after restart")
	case <-time.After(250 * time.Millisecond):
	}
	check(t, r.PauseFromUI(true))
	n = calls.Load()
	time.Sleep(1100 * time.Millisecond)
	if calls.Load() != n {
		t.Fatal("polling while paused")
	}
}
