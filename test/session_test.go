package test

import (
	"context"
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
	"github.com/Autumn-27/artex/internal/project"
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
	req := agent.LocalTurn{Role: "main", TranscriptDir: filepath.Join(root, "session"), Prompt: "local fixture"}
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

func TestMainInlineTextRespectsUploadsAndInternalTurns(t *testing.T) {
	starts := make(chan agent.LocalTurn, 8)
	ready := make(chan struct{})
	proceed := make(chan struct{})
	defer func() {
		select {
		case <-proceed:
		default:
			close(proceed)
		}
	}()
	var calls atomic.Int32
	cfg := localFixture(t, func(req localRequest) string {
		switch calls.Add(1) {
		case 1:
			close(ready)
			select {
			case <-proceed:
			case <-time.After(5 * time.Second):
				t.Error("did not queue follow-up")
			}
			return `"message":{"role":"assistant","content":null,"tool_calls":[{"id":"q","type":"function","function":{"name":"project_status","arguments":"{}"}}]},"finish_reason":"tool_calls"`
		case 2:
			raw, _ := json.Marshal(req.Messages)
			body := string(raw)
			if strings.Count(body, "quick-question") != 1 || !strings.Contains(body, "用户追加消息") || strings.Contains(body, "private-notice") || strings.Contains(body, "later-text") || strings.Contains(body, "attachment-note") {
				t.Errorf("unexpected request boundary: %s", body)
			}
		default:
			t.Error("unexpected request")
		}
		return `"message":{"role":"assistant","content":"combined reply"},"finish_reason":"stop"`
	})
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if v.Message == "first question" {
			return agent.RunLocal(ctx, cfg, v)
		}
		if v.Message == "private-notice" {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "individual reply", nil
	})
	_, err := r.SendFiles("main", "first question", nil)
	check(t, err)
	first := receiveTurn(t, starts)
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("model was not called")
	}
	_, err = r.Send("main", "private-notice")
	check(t, err)
	appended, err := r.SendFiles("main", "quick-question", nil)
	check(t, err)
	_, err = r.SendFiles("main", "attachment-note", []project.Upload{{Name: "fixture.txt", Data: []byte("hello")}})
	check(t, err)
	_, err = r.SendFiles("main", "later-text", nil)
	check(t, err)
	close(proceed)
	upload := receiveTurn(t, starts)
	next := receiveTurn(t, starts)
	internal := receiveTurn(t, starts)
	if first.ID != upload.ID || !strings.HasPrefix(upload.Message, "attachment-note") || next.Message != "later-text" || internal.Message != "private-notice" || calls.Load() != 2 {
		t.Fatalf("incorrect follow-up order: %q %q %q", upload.Message, next.Message, internal.Message)
	}
	var status string
	var noFinish bool
	check(t, r.P.DB.QueryRow("SELECT status, finished_ms IS NULL FROM turns WHERE id=?", appended).Scan(&status, &noFinish))
	if status != "delivered" || !noFinish {
		t.Fatal("inline question was replayed or marked as a standalone result", status)
	}
	_, err = r.SendFiles("main", "for-user-turn-only", nil)
	check(t, err)
	if internal.Inbox != nil && (internal.Inbox.UserInput || len(internal.Inbox.Peek(t.Context(), 0)) != 0) {
		t.Fatal("internal turn gained access to user input")
	}
}

func TestMainInlineTextFallsBackToStandaloneTurn(t *testing.T) {
	starts := make(chan agent.LocalTurn, 4)
	finish := make(chan struct{})
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		select {
		case <-finish:
			return "done", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	_, err := r.SendFiles("main", "first", nil)
	check(t, err)
	first := receiveTurn(t, starts)
	_, err = r.SendFiles("main", "follow-up", nil)
	check(t, err)
	if first.Inbox == nil || len(first.Inbox.Peek(t.Context(), 0)) != 1 {
		t.Fatal("missing follow-up")
	}
	close(finish)
	if next := receiveTurn(t, starts); next.Message != "follow-up" || next.ID != first.ID {
		t.Fatal("peek consumed a prompt despite no subsequent model request")
	}
}

func TestLiveReportRespectsQueueOrder(t *testing.T) {
	starts := make(chan agent.LocalTurn, 8)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if v.Role == "solver" {
			return "a result", nil
		}
		<-ctx.Done()
		return "", ctx.Err()
	})
	_, _, err := r.Import(project.Input{Name: "reports"})
	check(t, err)
	owner := receiveTurn(t, starts)
	child, err := r.Delegate(owner.ID, "solver", "first")
	check(t, err)
	receiveTurn(t, starts)
	deadline := time.Now().Add(3 * time.Second)
	var batch []agent.TurnMessage
	for len(batch) == 0 {
		batch = owner.Inbox.Peek(t.Context(), 0)
		if time.Now().After(deadline) {
			t.Fatal("no inline report")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(batch) != 1 || !strings.Contains(batch[0].Text, child.ID) {
		t.Fatal("missing child identity")
	}
	_, err = r.SendFiles(owner.ID, "please wait", nil)
	check(t, err)
	_, err = r.Delegate(owner.ID, "solver", "second")
	check(t, err)
	receiveTurn(t, starts)
	deadline = time.Now().Add(3 * time.Second)
	for {
		var queued int
		check(t, r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE session_id=? AND status='queued' AND request_key LIKE 'report:%'", owner.ID).Scan(&queued))
		if queued == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second report missing")
		}
		time.Sleep(5 * time.Millisecond)
	}
	owner.Inbox.Delivered(batch[0].ID)
	if len(owner.Inbox.Peek(t.Context(), 0)) != 0 {
		t.Fatal("skipped user input to deliver second report")
	}
}
