package test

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

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/norma/transcript"
)

type localRequest struct {
	Messages []json.RawMessage
	Tools    []struct{ Function struct{ Name string } }
}

func localFixture(t *testing.T, reply func(localRequest) string) agent.Config {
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
	cfg := agent.ConfigFrom("openai", "fixture-model", server.URL+"/v1", "fixture-only", "")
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
	req := agent.LocalTurn{Role: "main", TranscriptDir: filepath.Join(root, "session"), Prompt: "local fixture", MaxTurns: 2, MaxDuration: time.Minute}
	for i, item := range []struct{ id, msg string }{{"main-A", "first session"}, {"main-B", "other session"}, {"main-A", "continue"}} {
		req.ID, req.Message = item.id, item.msg
		req.WorkDir = filepath.Join(root, "work", item.id)
		got, err := agent.RunLocal(t.Context(), cfg, req)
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
	_, err = agent.RunLocal(t.Context(), cfg, req)
	var resumeErr *agent.SessionResumeError
	if !errors.As(err, &resumeErr) || calls.Load() != 3 {
		t.Fatalf("corrupt history reached provider: %v", err)
	}
}
