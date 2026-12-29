package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestPlatformEventStreamDeliversMainEventsWithLatency(t *testing.T) {
	var mu sync.Mutex
	served := false
	called := map[string]int{}
	occurred := time.Now().UTC().Add(-150 * time.Millisecond).Truncate(time.Millisecond)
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
		if message.Method == "tools/list" {
			result = map[string]any{"tools": []any{map[string]any{"name": contest.EventStreamTool}}}
		}
		if message.Method == "tools/call" {
			name, _ := message.Params["name"].(string)
			mu.Lock()
			called[name]++
			batch := map[string]any{"cursor": "v1:0", "events": []any{}}
			if name == contest.EventStreamTool {
				batch = map[string]any{"cursor": "v1:1", "events": []any{}}
				if !served {
					served = true
					batch["events"] = []any{map[string]any{
						"id": "evt-hint-1", "type": "hint.published", "route": "main",
						"occurred_at": occurred.Format(time.RFC3339Nano),
						"subject":     map[string]any{"kind": "challenge", "id": "external-1", "name": "Demo"},
						"data":        map[string]any{"text": "STREAM_HINT_PLACEHOLDER", "tier": 1},
					}}
				}
			}
			mu.Unlock()
			result = map[string]any{
				"structuredContent": batch,
				"content":           []any{map[string]any{"type": "text", "text": "{}"}},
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
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	p, err := project.Create(cfg.Root, "event-stream", "manual")
	if err != nil {
		t.Fatal(err)
	}
	turns := make(chan agent.LocalTurn, 8)
	r, err := OpenPaused(t.Context(), p, cfg, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		turns <- turn
		return "ok", nil
	})
	if err != nil {
		_ = p.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.Close()
		_ = p.Close()
	})
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.PauseFromUI(false); err != nil {
		t.Fatal(err)
	}
	select {
	case turn := <-turns:
		if turn.Role != "main" || !strings.Contains(turn.Message, "STREAM_HINT_PLACEHOLDER") ||
			!strings.Contains(turn.Message, "evt-hint-1") {
			t.Fatalf("unexpected platform event turn: %+v", turn)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("Main did not receive the platform event stream")
	}
	var occurredMS, ingestedMS, enqueuedMS, deliveredMS int64
	if err := p.DB.QueryRow(`SELECT occurred_ms,ingested_ms,enqueued_ms,delivered_ms
 FROM platform_events WHERE server='fixture' AND event_id='evt-hint-1'`).Scan(&occurredMS, &ingestedMS, &enqueuedMS, &deliveredMS); err != nil {
		t.Fatal(err)
	}
	if ingestedMS < occurredMS || enqueuedMS < ingestedMS || deliveredMS < enqueuedMS {
		t.Fatalf("invalid latency chain: occurred=%d ingested=%d enqueued=%d delivered=%d",
			occurredMS, ingestedMS, enqueuedMS, deliveredMS)
	}
	var cursor string
	if err := p.DB.QueryRow("SELECT cursor FROM platform_sync WHERE server='fixture'").Scan(&cursor); err != nil || cursor != "v1:1" {
		t.Fatalf("cursor=%q err=%v", cursor, err)
	}
	mu.Lock()
	defer mu.Unlock()
	for name := range called {
		if name != contest.EventStreamTool {
			t.Errorf("unexpected MCP tool call %q", name)
		}
	}
	if called[contest.EventStreamTool] == 0 {
		t.Fatal("canonical event stream was never called")
	}
}

func TestPlatformEventIngestionIsIdempotent(t *testing.T) {
	p, err := project.Create(t.TempDir(), "event-dedupe", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r := &Runtime{P: p}
	if _, err := p.DB.Exec(tables); err != nil {
		t.Fatal(err)
	}
	event := contest.PlatformEvent{
		ID: "evt-duplicate", Type: "announcement.published", Route: "main", OccurredAt: time.Now().UTC(),
		Data: map[string]any{"body": "once"},
	}
	batch := &contest.EventBatch{Cursor: "v1:7", Events: []contest.PlatformEvent{event}}
	if err := r.ingestPlatformBatch("fixture", batch); err != nil {
		t.Fatal(err)
	}
	if err := r.ingestPlatformBatch("fixture", batch); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := p.DB.QueryRow("SELECT count(*) FROM platform_events WHERE server='fixture' AND event_id='evt-duplicate'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("duplicate event count=%d err=%v", count, err)
	}
	var cursor string
	if err := p.DB.QueryRow("SELECT cursor FROM platform_sync WHERE server='fixture'").Scan(&cursor); err != nil || cursor != "v1:7" {
		t.Fatalf("cursor=%q err=%v", cursor, err)
	}
}

func TestCancelledPlatformEventTurnIsDeliveredAgain(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["fixture"] = contest.Config{URL: "http://127.0.0.1:1"}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	p, err := project.Create(cfg.Root, "event-redelivery", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	turns := make(chan agent.LocalTurn, 4)
	r, err := OpenPaused(t.Context(), p, cfg, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		turns <- turn
		return "ok", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}

	event := contest.PlatformEvent{
		ID: "evt-retry", Type: "announcement.published", Route: "main", OccurredAt: time.Now().UTC(),
		Data: map[string]any{"title": "retry", "body": "must survive cancellation"},
	}
	if err := r.ingestPlatformBatch("fixture", &contest.EventBatch{Cursor: "v1:1", Events: []contest.PlatformEvent{event}}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute).UnixMilli()
	res, err := p.DB.Exec(`INSERT INTO turns(session_id,message,status,result,queued_ms,started_ms,finished_ms,request_key)
 VALUES(?,'old event batch','cancelled','项目已暂停。',?,?,?,'platform:evt-retry')`,
		p.Info.MainID, old, old, old+1)
	if err != nil {
		t.Fatal(err)
	}
	oldID, _ := res.LastInsertId()
	if _, err := p.DB.Exec(`UPDATE platform_events SET turn_id=?,enqueued_ms=? WHERE server='fixture' AND event_id='evt-retry'`,
		oldID, old); err != nil {
		t.Fatal(err)
	}
	if err := r.PauseFromUI(false); err != nil {
		t.Fatal(err)
	}

	select {
	case turn := <-turns:
		if !strings.Contains(turn.Message, "evt-retry") || !strings.Contains(turn.Message, "must survive cancellation") {
			t.Fatalf("unexpected redelivered turn: %+v", turn)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled platform event was not delivered again")
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		var turnID, deliveredMS, processedMS int64
		err = p.DB.QueryRow(`SELECT turn_id,delivered_ms,processed_ms FROM platform_events
 WHERE server='fixture' AND event_id='evt-retry'`).Scan(&turnID, &deliveredMS, &processedMS)
		if err == nil && turnID != oldID && deliveredMS > 0 && processedMS > 0 {
			var status, key string
			if err := p.DB.QueryRow("SELECT status,request_key FROM turns WHERE id=?", turnID).Scan(&status, &key); err != nil {
				t.Fatal(err)
			}
			if status != "completed" || key != "platform:evt-retry:retry:1" {
				t.Fatalf("unexpected retry turn status=%q key=%q", status, key)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retry lifecycle did not settle: turn=%d delivered=%d processed=%d err=%v", turnID, deliveredMS, processedMS, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
