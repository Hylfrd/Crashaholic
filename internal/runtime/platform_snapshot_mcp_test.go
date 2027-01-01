package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestMCPWithoutSyncEventsUsesBoundReadOnlySnapshot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var message struct {
			ID     *int64         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.NewDecoder(req.Body).Decode(&message) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if message.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := any(map[string]any{"protocolVersion": "2025-06-18"})
		switch message.Method {
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{
				"name":        "arbitrary_problem_catalog",
				"description": "Read-only problem catalogue.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				"annotations": map[string]any{"readOnlyHint": true, "destructiveHint": false},
			}}}
		case "tools/call":
			result = map[string]any{
				"structuredContent": map[string]any{"records": []any{map[string]any{
					"opaqueIdentifier": "P-77", "display": "Different field names", "rank": "hard",
				}}},
				"content": []any{map[string]any{"type": "text", "text": "{}"}},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": *message.ID, "result": result})
	}))
	defer server.Close()

	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["fixture"] = contest.Config{URL: server.URL}
	p, err := project.Create(cfg.Root, "snapshot-fallback", "manual")
	if err != nil {
		t.Fatal(err)
	}
	r, err := OpenPaused(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", nil
	})
	if err != nil {
		_ = p.Close()
		t.Fatal(err)
	}
	defer func() { r.Close(); _ = p.Close() }()
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`INSERT INTO platform_sources
 (server,method,arguments,items_path,id_path,name_path,difficulty_path,next_path,cursor_argument,updated_ms)
 VALUES('fixture','arbitrary_problem_catalog','{}','/records','/opaqueIdentifier','/display','/rank','','',?)`,
		time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := r.PauseFromUI(false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(6 * time.Second)
	for {
		var count int
		if err := p.DB.QueryRow(`SELECT count(*) FROM platform_events
 WHERE server='fixture' AND challenge_external_id='P-77' AND type='challenge.snapshot'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("bound MCP snapshot did not produce an automatic-admission event")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
