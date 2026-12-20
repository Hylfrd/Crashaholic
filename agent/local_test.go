package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

type localRequest struct {
	Messages []json.RawMessage
	Tools    []struct{ Function struct{ Name string } }
}

func localFixture(t *testing.T, reply func(localRequest) string) Config {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in localRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"fixture","object":"chat.completion","choices":[{"index":0,%s}]}`, reply(in))
	}))
	t.Cleanup(server.Close)
	cfg := ConfigFrom("openai", "fixture-model", server.URL+"/v1", "fixture-only", "")
	cfg.Stream = false
	return cfg
}

func TestLocalMainResumesOnlyOwnTranscript(t *testing.T) {
	var calls atomic.Int32
	cfg := localFixture(t, func(in localRequest) string {
		if len(in.Tools) != 0 {
			t.Errorf("implicit tools %v", in.Tools)
		}
		raw, _ := json.Marshal(in.Messages)
		body := string(raw)
		switch calls.Add(1) {
		case 2:
			if strings.Contains(body, "first session") {
				t.Error("another session saw the first prompt")
			}
		case 3:
			if !strings.Contains(body, "first session") || !strings.Contains(body, "reply-1") || strings.Contains(body, "other session") {
				t.Errorf("unexpected restored history %s", body)
			}
		}
		return fmt.Sprintf(`"message":{"role":"assistant","content":"reply-%d"},"finish_reason":"stop"`, calls.Load())
	})
	root := t.TempDir()
	req := LocalTurn{Role: "main", TranscriptDir: filepath.Join(root, "session"), Prompt: "local fixture", MaxTurns: 2, MaxDuration: time.Minute}
	for i, item := range []struct{ id, msg string }{{"main-A", "first session"}, {"main-B", "other session"}, {"main-A", "continue"}} {
		req.ID, req.Message = item.id, item.msg
		req.WorkDir = filepath.Join(root, "work", item.id)
		got, err := RunLocal(t.Context(), cfg, req)
		if err != nil || got != fmt.Sprintf("reply-%d", i+1) {
			t.Fatalf("%q: %v", got, err)
		}
	}
	store := transcript.NewStore(req.TranscriptDir)
	records, err := store.Load(store.MainPath(req.ID))
	if err != nil || len(records) != 4 {
		t.Fatalf("records=%d err=%v", len(records), err)
	}
	if _, err := os.Stat(filepath.Join(req.WorkDir, ".research")); !os.IsNotExist(err) {
		t.Fatal("main acquired a research runtime")
	}
	if err := os.WriteFile(store.MainPath(req.ID), []byte("invalid-json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = RunLocal(t.Context(), cfg, req)
	var resumeErr *SessionResumeError
	if !errors.As(err, &resumeErr) || calls.Load() != 3 {
		t.Fatalf("corrupt history reached provider: %v", err)
	}
}

func TestLocalSolverReportsBeforeCompletion(t *testing.T) {
	var calls atomic.Int32
	observed := 0
	work := t.TempDir()
	cfg := localFixture(t, func(in localRequest) string {
		tools := map[string]bool{}
		for _, v := range in.Tools {
			name := v.Function.Name
			if !strings.HasPrefix(name, "research_") && name != "deliver_fixture" {
				t.Errorf("unexpected tool %s", name)
			}
			tools[name] = true
		}
		if !tools["deliver_fixture"] || !tools["research_status"] {
			t.Errorf("missing tools %v", tools)
		}
		id := calls.Add(1)
		tool, arguments := "deliver_fixture", "{}"
		if id != 1 {
			if observed != 1 {
				t.Errorf("report not delivered before next call: %d", observed)
			}
			memory, err := NewResearchMemory(work)
			if err != nil {
				t.Error(err)
				return `"message":{"role":"assistant","content":"fixture unavailable"},"finish_reason":"stop"`
			}
			state, err := memory.Snapshot()
			if err != nil || len(state.Observations) != 1 {
				t.Errorf("missing evidence %v", err)
				return `"message":{"role":"assistant","content":"no evidence"},"finish_reason":"stop"`
			}
			tool = "research_status"
			arguments = fmt.Sprintf(`{"status":"completed","summary":"delivered","evidence_ids":[%q]}`, state.Observations[0].ID)
		}
		return fmt.Sprintf(`"message":{"role":"assistant","tool_calls":[{"id":"fixture-%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"`, id, tool, arguments)
	})
	req := LocalTurn{Role: "solver", ID: "solver-A", WorkDir: work, TranscriptDir: filepath.Join(t.TempDir(), "session", "example"),
		Prompt: "local fixture", Message: "send fixture", MaxTurns: 2, MaxDuration: time.Minute,
		Tools: []actool.CoreTool{researchFixtureTool("deliver_fixture", false, &observed)}}
	got, err := RunLocal(t.Context(), cfg, req)
	if err != nil || got != "delivered" || calls.Load() != 2 || observed != 1 {
		t.Fatalf("got %q err=%v calls=%d delivered=%d", got, err, calls.Load(), observed)
	}
}
