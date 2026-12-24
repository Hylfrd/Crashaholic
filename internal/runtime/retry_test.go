package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/settings"
)

func retryFixture(t *testing.T, run Runner) *Runtime {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	p, err := project.Create(cfg.Root, "retry-fixture", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	r, err := Open(t.Context(), p, cfg, run)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	r.retrySleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return r
}

func TestTransientFailureRetriesUpToFiveAndStopsOnSuccess(t *testing.T) {
	var attempts atomic.Int32
	r := retryFixture(t, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		if attempts.Add(1) <= 3 {
			return "", errors.New("openai: status 429: gateway_queue_full Too many pending requests")
		}
		return "recovered", nil
	})
	if _, err := r.Send("main", "do the work"); err != nil {
		t.Fatal(err)
	}
	waitTurnStatus(t, r, r.P.Info.MainID, "completed")
	if attempts.Load() != 4 {
		t.Fatalf("attempts=%d, want 4", attempts.Load())
	}
	var result string
	if err := r.P.DB.QueryRow("SELECT result FROM turns WHERE session_id=? ORDER BY id DESC LIMIT 1", r.P.Info.MainID).Scan(&result); err != nil || result != "recovered" {
		t.Fatalf("result=%q err=%v", result, err)
	}
	rows, err := r.P.RecentHistory(r.P.Info.MainID, "Main", 0)
	if err != nil || len(rows) != 5 {
		t.Fatalf("history=%+v err=%v", rows, err)
	}
	for i, count := range []string{"1/5", "2/5", "3/5"} {
		row := rows[i+1]
		if row.Detail != count || row.Text != "openai: status 429: gateway_queue_full Too many pending requests" {
			t.Fatalf("lost retry detail: %+v", row)
		}
	}
}

func TestTransientFailureExhaustionFailsAndNotifiesParent(t *testing.T) {
	var triageAttempts atomic.Int32
	turns := make(chan agent.LocalTurn, 32)
	r := retryFixture(t, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		turns <- turn
		if turn.Role == "triage" {
			triageAttempts.Add(1)
			return "", errors.New("openai: status 503: service temporarily unavailable")
		}
		return "ok", nil
	})
	if _, _, err := r.Import(project.Input{Name: "always-fails"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	report := ""
	for report == "" {
		select {
		case turn := <-turns:
			if turn.Role == "main" && strings.Contains(turn.Message, "已自动重试 5 次仍失败") {
				report = turn.Message
			}
		case <-deadline:
			t.Fatal("Main did not receive the exhausted failure report")
		}
	}
	if triageAttempts.Load() != maxRunRetries+1 {
		t.Fatalf("triage attempts=%d, want %d", triageAttempts.Load(), maxRunRetries+1)
	}
	if !strings.Contains(report, "failed") || !strings.Contains(report, "status 503") {
		t.Fatalf("unexpected parent report: %s", report)
	}
	var status, result string
	if err := r.P.DB.QueryRow("SELECT status,result FROM turns WHERE session_id IN (SELECT id FROM sessions WHERE role='triage') ORDER BY id DESC LIMIT 1").Scan(&status, &result); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || !strings.Contains(result, "已自动重试 5 次仍失败") {
		t.Fatalf("status=%q result=%q", status, result)
	}
}

func TestRetryAfterSuccessfulModelRequest(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch calls.Add(1) {
		case 3, 5:
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		default:
			http.Error(w, "fixture unavailable", http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	r := retryFixture(t, func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		cfg := agent.ConfigFrom("openai", "fixture", server.URL+"/v1", "fixture", "")
		cfg.Stream = false
		result, err := agent.RunLocal(ctx, cfg, turn)
		if err == nil && calls.Load() == 3 {
			return agent.RunLocal(ctx, cfg, turn)
		}
		return result, err
	})
	if _, err := r.Send("main", "fixture"); err != nil {
		t.Fatal(err)
	}
	waitTurnStatus(t, r, r.P.Info.MainID, "completed")
	var counts string
	err := r.P.DB.QueryRow(`SELECT group_concat(json_extract(detail,'$.attempt') ORDER BY id)
 FROM events WHERE kind='turn_retry'`).Scan(&counts)
	if err != nil || calls.Load() != 5 || counts != "1,2,1" {
		t.Fatalf("requests=%d retries=%q err=%v", calls.Load(), counts, err)
	}
}

func TestRetryPolicy(t *testing.T) {
	for _, err := range []error{errors.New("unknown provider failure"), context.DeadlineExceeded, &agent.ResearchIncompleteError{Status: "interrupted"}} {
		if !shouldRetryRun(err) {
			t.Errorf("not retried: %v", err)
		}
	}
	if shouldRetryRun(context.Canceled) {
		t.Error("canceled execution was retried")
	}
	for _, status := range []string{"blocked", "waiting", "cancelled", "paused", "stalled", "timed_out", "budget_exhausted"} {
		if shouldRetryRun(&agent.ResearchIncompleteError{Status: status}) {
			t.Errorf("replayed %s", status)
		}
	}
}

func TestProtocolFailureRetriesInSameTurnAndSucceeds(t *testing.T) {
	var attempts atomic.Int32
	var mu sync.Mutex
	var triageMessages []string
	r := retryFixture(t, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		if turn.Role != "triage" {
			return "ok", nil
		}
		mu.Lock()
		triageMessages = append(triageMessages, turn.Message)
		mu.Unlock()
		if attempts.Add(1) == 1 {
			cause := &agent.FlashProtocolError{Code: "invalid_arguments", Detail: "工具参数必须是完整 JSON 对象，拒绝替换为默认空参数"}
			return "", &agent.ResearchIncompleteError{Status: "failed", Detail: cause.Error(), Cause: cause}
		}
		return "recovered", nil
	})
	if _, _, err := r.Import(project.Input{Name: "protocol-retry"}); err != nil {
		t.Fatal(err)
	}
	var sessionID string
	if err := r.P.DB.QueryRow("SELECT id FROM sessions WHERE role='triage' ORDER BY rowid DESC LIMIT 1").Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	waitTurnStatus(t, r, sessionID, "completed")
	if attempts.Load() != 2 {
		t.Fatalf("triage attempts=%d, want 2", attempts.Load())
	}
	var turns int
	if err := r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE session_id=?", sessionID).Scan(&turns); err != nil || turns != 1 {
		t.Fatalf("turns=%d err=%v, want one turn retried in place", turns, err)
	}
	var retries int
	if err := r.P.DB.QueryRow("SELECT count(*) FROM events WHERE kind='turn_retry' AND session_id=?", sessionID).Scan(&retries); err != nil || retries != 1 {
		t.Fatalf("retry events=%d err=%v, want 1", retries, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(triageMessages) != 2 || strings.Contains(triageMessages[0], "[宿主重试]") || !strings.Contains(triageMessages[1], "[宿主重试]") {
		t.Fatalf("unexpected retry messages: %#v", triageMessages)
	}
}

func waitTurnStatus(t *testing.T, r *Runtime, sessionID, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var status string
		err := r.P.DB.QueryRow("SELECT status FROM turns WHERE session_id=? ORDER BY id DESC LIMIT 1", sessionID).Scan(&status)
		if err == nil && status == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("turn status=%q err=%v, want %q", status, err, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
