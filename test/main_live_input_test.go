package test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
)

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
