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

// The wire name is deliberately absent from the contest compatibility map.
func TestProjectMCPDynamicSchema(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var m struct {
			ID     int
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if json.NewDecoder(req.Body).Decode(&m) != nil {
			t.Error("bad request")
			return
		}
		result := ""
		switch m.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18"}`
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result = `{"tools":[{"name":"room.note-v2","description":"Save a project note","inputSchema":{"type":"object","required":["title"],"properties":{"title":{"type":"string"}}}},{"name":"room_summary","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{}}}]}`
		case "tools/call":
			if m.Params.Name != "room.note-v2" || m.Params.Arguments["title"] != "test" {
				t.Errorf("unexpected call: %v", m.Params)
			}
			calls.Add(1)
			result = `{"content":[{"type":"text","text":"saved"}]}`
		default:
			t.Error(m.Method)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, m.ID, result)
	}))
	defer srv.Close()
	for _, mode := range []string{"manual", "auto"} {
		t.Run(mode, func(t *testing.T) {
			cfg, err := settings.Load(t.TempDir())
			check(t, err)
			cfg.Servers["fixture"] = contest.Config{URL: srv.URL}
			cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
			p, err := project.Create(cfg.Root, "project", mode)
			check(t, err)
			defer p.Close()
			turns := make(chan agent.LocalTurn, 2)
			r, err := rt.Open(t.Context(), p, cfg, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
				turns <- v
				<-ctx.Done()
				return "", ctx.Err()
			})
			check(t, err)
			defer r.Close()
			check(t, r.Configure("fixture", "", "", nil))
			if mode == "auto" {
				if r.PauseFromUI(false) == nil {
					t.Fatal("automatic start without schedule")
				}
				check(t, r.Schedule(time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339)))
				check(t, r.PauseFromUI(false))
			}
			_, err = r.SendFiles("main", "save a note", nil)
			check(t, err)
			main := receiveTurn(t, turns)
			countBeforeInspect := calls.Load()
			for _, name := range []string{"list_challenges", "contest_catalog", "contest_import", "conversation_create", "conversation_update"} {
				found := false
				for _, tool := range main.Tools {
					if tool.Name() == name {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: missing %s", mode, name)
				}
			}
			gotSchema := reviewCall(t, main, "discover_contest", map[string]string{"method": "room.note-v2"}, false)
			if !strings.Contains(gotSchema, "input_schema") || !strings.Contains(gotSchema, "mcp__project_") {
				t.Fatalf("missing schema: %s", gotSchema)
			}
			if calls.Load() != countBeforeInspect {
				t.Fatal("inspection should not execute methods")
			}
			before := calls.Load()
			var got, localCreate bool
			for _, tool := range main.Tools {
				if tool.Name() == "conversation_create" {
					localCreate = true
				}
				if !strings.HasPrefix(tool.Name(), "mcp__project_fixture__room_note-v2_") {
					continue
				}
				got = true
				result, err := tool.Call(t.Context(), json.RawMessage(`{"title":3}`), nil)
				check(t, err)
				if !result.IsError {
					t.Fatal("wrong schema allowed")
				}
				result, err = tool.Call(t.Context(), json.RawMessage(`{"title":"test"}`), nil)
				check(t, err)
				if result.IsError || result.Flatten() != "saved" {
					t.Fatal(result.Flatten())
				}
				result, err = tool.Call(t.Context(), json.RawMessage(`{ "title" : "test" }`), nil)
				check(t, err)
				if !result.IsError || !strings.Contains(result.Flatten(), "未重复发送") {
					t.Fatal("duplicate mutation not suppressed", result.Flatten())
				}
				check(t, r.PauseFromUI(true))
				result, err = tool.Call(t.Context(), json.RawMessage(`{"title":"new"}`), nil)
				check(t, err)
				if !result.IsError {
					t.Fatal("stale tool usable while paused")
				}
			}
			if !got || !localCreate || calls.Load() != before+1 {
				t.Fatalf("tool missing, delivery mode changed or duplicate request: %v %v %v", got, localCreate, calls.Load())
			}
		})
	}
}
