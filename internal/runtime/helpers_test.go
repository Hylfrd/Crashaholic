package runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func helperTestChallenge(t *testing.T, r *Runtime) (project.Challenge, project.Session) {
	t.Helper()
	c, _, err := r.Import(project.Input{Name: "helper puzzle", Category: "misc"})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := r.P.Sessions(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.Role == "triage" {
			return c, s
		}
	}
	t.Fatal("triage session missing")
	return project.Challenge{}, project.Session{}
}

func waitHelperCalls(t *testing.T, r *Runtime, where string, want int, args ...any) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var got int
		if err := r.P.DB.QueryRow("SELECT count(*) FROM helper_calls WHERE "+where, args...).Scan(&got); err == nil && got >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("helper calls did not reach %d for %s", want, where)
}

func TestHelperSharedSessionRoutesEachCaller(t *testing.T) {
	var mu sync.Mutex
	var messages []string
	var vendorNeutral bool
	r := retryFixture(t, func(_ context.Context, cfg agent.Config, turn agent.LocalTurn) (string, error) {
		if isHelperRole(turn.Role) {
			mu.Lock()
			messages = append(messages, turn.Message)
			vendorNeutral = cfg.DisableVendorOptimizations
			mu.Unlock()
			switch {
			case strings.Contains(turn.Message, "task-alpha"):
				return "answer-alpha", nil
			case strings.Contains(turn.Message, "task-beta"):
				return "answer-beta", nil
			}
		}
		return "ok", nil
	})
	c, triage := helperTestChallenge(t, r)
	alpha, err := r.P.NewSession(c.ID, triage.ID, "solver")
	if err != nil {
		t.Fatal(err)
	}
	beta, err := r.P.NewSession(c.ID, triage.ID, "solver")
	if err != nil {
		t.Fatal(err)
	}
	for _, ask := range []struct {
		caller string
		task   string
	}{{alpha.ID, "task-alpha"}, {beta.ID, "task-beta"}} {
		got, err := r.AskHelper(ask.caller, helperGPTHelper, ask.task)
		if err != nil || got["status"] != "queued" {
			t.Fatalf("ask %s: %+v err=%v", ask.task, got, err)
		}
	}
	waitHelperCalls(t, r, "status='completed'", 2)
	var sessions, callers int
	if err := r.P.DB.QueryRow("SELECT count(DISTINCT helper_session_id),count(DISTINCT caller_session_id) FROM helper_calls").Scan(&sessions, &callers); err != nil {
		t.Fatal(err)
	}
	if sessions != 1 || callers != 2 {
		t.Fatalf("helper sessions=%d callers=%d", sessions, callers)
	}
	mu.Lock()
	joined := strings.Join(messages, "\n")
	neutral := vendorNeutral
	mu.Unlock()
	if !neutral {
		t.Fatal("helper execution did not disable vendor-specific optimizations")
	}
	if !strings.Contains(joined, alpha.ID) || !strings.Contains(joined, beta.ID) ||
		!strings.Contains(joined, "task-alpha") || !strings.Contains(joined, "task-beta") {
		t.Fatalf("shared session lost call envelopes: %s", joined)
	}
	for _, want := range []struct {
		session project.Session
		answer  string
	}{{alpha, "answer-alpha"}, {beta, "answer-beta"}} {
		var got int
		if err := r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE session_id=? AND message LIKE ?", want.session.ID, "%"+want.answer+"%").Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == 0 {
			t.Fatalf("%s did not receive %s", want.session.ID, want.answer)
		}
	}
}

func TestHelperQuotaLimitGrantAndReplay(t *testing.T) {
	r := retryFixture(t, func(_ context.Context, _ agent.Config, _ agent.LocalTurn) (string, error) {
		return "ok", nil
	})
	c, triage := helperTestChallenge(t, r)
	caller, err := r.P.NewSession(c.ID, triage.ID, "solver")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < helperBaseQuota("solver"); i++ {
		got, err := r.AskHelper(caller.ID, helperGeminiHelper, "question")
		if err != nil || got["status"] != "queued" {
			t.Fatalf("call %d: %+v err=%v", i, got, err)
		}
	}
	blocked, err := r.AskHelper(caller.ID, helperGeminiHelper, "needs another call")
	if err != nil {
		t.Fatal(err)
	}
	if blocked["status"] != "limit_reached" {
		t.Fatalf("over quota = %+v", blocked)
	}
	requestID, _ := blocked["request_id"].(string)
	if requestID == "" {
		t.Fatal("missing limit request id")
	}
	var notified int
	if err := r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE session_id=? AND message LIKE ?", r.P.Info.MainID, "%"+requestID+"%").Scan(&notified); err != nil || notified != 1 {
		t.Fatalf("Main limit notifications=%d err=%v", notified, err)
	}
	first, err := r.GrantHelperCalls(requestID, 2, "request", false, "internal quota notice", "auto:quota")
	if err != nil || first["status"] != "confirmation_required" {
		t.Fatalf("request grant: %+v err=%v", first, err)
	}
	if _, err := r.GrantHelperCalls(requestID, 2, "user_confirmed", false, "同意", "internal"); err == nil {
		t.Fatal("internal notice was accepted as user confirmation")
	}
	granted, err := r.GrantHelperCalls(requestID, 2, "user_confirmed", true, "同意给这个 solver 追加两次", "user:grant")
	if err != nil || granted["status"] != "granted" {
		t.Fatalf("confirmed grant: %+v err=%v", granted, err)
	}
	var calls, bonus int
	var status string
	if err := r.P.DB.QueryRow("SELECT count(*) FROM helper_calls WHERE caller_session_id=? AND helper_role=?", caller.ID, helperGeminiHelper).Scan(&calls); err != nil {
		t.Fatal(err)
	}
	if err := r.P.DB.QueryRow("SELECT coalesce(sum(extra_calls),0) FROM helper_grants WHERE caller_session_id=? AND helper_role=?", caller.ID, helperGeminiHelper).Scan(&bonus); err != nil {
		t.Fatal(err)
	}
	if err := r.P.DB.QueryRow("SELECT status FROM helper_limit_requests WHERE id=?", requestID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if calls != helperBaseQuota("solver")+1 || bonus != 2 || status != "granted" {
		t.Fatalf("calls=%d bonus=%d status=%q", calls, bonus, status)
	}
	var replayed string
	if err := r.P.DB.QueryRow("SELECT message FROM turns WHERE session_id=(SELECT helper_session_id FROM helper_calls WHERE caller_session_id=? ORDER BY created_ms DESC LIMIT 1) ORDER BY id DESC LIMIT 1", caller.ID).Scan(&replayed); err != nil || !strings.Contains(replayed, "needs another call") {
		t.Fatalf("replayed request=%q err=%v", replayed, err)
	}
}

func TestHelperGrantToolOnlyExposedForOpenRequest(t *testing.T) {
	r := retryFixture(t, func(_ context.Context, _ agent.Config, _ agent.LocalTurn) (string, error) {
		return "ok", nil
	})
	c, triage := helperTestChallenge(t, r)
	caller, err := r.P.NewSession(c.ID, triage.ID, "solver")
	if err != nil {
		t.Fatal(err)
	}
	exposed := func() bool {
		for _, available := range r.mainTurnTools(Options{}, true, "同意追加两次", "user:grant") {
			if available.Name() == "grant_helper_calls" {
				return true
			}
		}
		return false
	}
	if exposed() {
		t.Fatal("grant tool exposed before any quota request")
	}
	for i := 0; i < helperBaseQuota("solver"); i++ {
		got, err := r.AskHelper(caller.ID, helperGPTHelper, "question")
		if err != nil || got["status"] != "queued" {
			t.Fatalf("call %d: %+v err=%v", i, got, err)
		}
	}
	if exposed() {
		t.Fatal("grant tool exposed at quota without a blocked request")
	}
	blocked, err := r.AskHelper(caller.ID, helperGPTHelper, "needs another call")
	if err != nil {
		t.Fatal(err)
	}
	requestID, _ := blocked["request_id"].(string)
	if blocked["status"] != "limit_reached" || requestID == "" {
		t.Fatalf("over quota = %+v", blocked)
	}
	if !exposed() {
		t.Fatal("grant tool hidden for waiting quota request")
	}
	first, err := r.GrantHelperCalls(requestID, 2, "request", false, "internal quota notice", "helper-limit")
	if err != nil || first["status"] != "confirmation_required" {
		t.Fatalf("request grant: %+v err=%v", first, err)
	}
	if !exposed() {
		t.Fatal("grant tool hidden while waiting for user confirmation")
	}
	granted, err := r.GrantHelperCalls(requestID, 2, "user_confirmed", true, "同意追加两次", "user:grant")
	if err != nil || granted["status"] != "granted" {
		t.Fatalf("confirmed grant: %+v err=%v", granted, err)
	}
	if exposed() {
		t.Fatal("grant tool remained exposed after request was granted")
	}
}

func TestHelperPolicyRefusalDoesNotRetry(t *testing.T) {
	var attempts atomic.Int32
	r := retryFixture(t, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		if turn.Role == helperGPTHelper {
			attempts.Add(1)
			return "I can't help with that cyber request.", nil
		}
		return "ok", nil
	})
	c, triage := helperTestChallenge(t, r)
	caller, err := r.P.NewSession(c.ID, triage.ID, "solver")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.AskHelper(caller.ID, helperGPTHelper, "blocked question"); err != nil {
		t.Fatal(err)
	}
	waitHelperCalls(t, r, "status='policy_refused'", 1)
	if attempts.Load() != 1 {
		t.Fatalf("policy refusal attempts=%d, want 1", attempts.Load())
	}
	if shouldRetryRun(errors.New("openai: content_policy_violation cyber safety")) {
		t.Fatal("policy refusal entered transient retry path")
	}
}

func TestHelperTransientFailureUsesExistingRetryPath(t *testing.T) {
	var attempts atomic.Int32
	r := retryFixture(t, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		if turn.Role == helperGeminiHelper {
			if attempts.Add(1) < 3 {
				return "", errors.New("openai: status 503: temporarily unavailable")
			}
			return "recovered world knowledge", nil
		}
		return "ok", nil
	})
	c, triage := helperTestChallenge(t, r)
	caller, err := r.P.NewSession(c.ID, triage.ID, "solver")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.AskHelper(caller.ID, helperGeminiHelper, "rare alphabet"); err != nil {
		t.Fatal(err)
	}
	waitHelperCalls(t, r, "status='completed'", 1)
	if attempts.Load() != 3 {
		t.Fatalf("transient attempts=%d, want 3", attempts.Load())
	}
}

func TestHelperCanBeDisabledIndependently(t *testing.T) {
	r := retryFixture(t, func(_ context.Context, _ agent.Config, _ agent.LocalTurn) (string, error) {
		return "ok", nil
	})
	c, triage := helperTestChallenge(t, r)
	caller, err := r.P.NewSession(c.ID, triage.ID, "solver")
	if err != nil {
		t.Fatal(err)
	}
	onDisk, err := settings.Load(r.Config.Root)
	if err != nil {
		t.Fatal(err)
	}
	next, err := settings.Update(onDisk, "agents", func(c *settings.Config) error {
		role := c.Agents[helperGPTHelper]
		enabled := false
		role.Enabled = &enabled
		c.Agents[helperGPTHelper] = role
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = next
	if _, err := r.AskHelper(caller.ID, helperGPTHelper, "task"); err == nil || !strings.Contains(err.Error(), "已关闭") {
		t.Fatalf("disabled GPT helper err=%v", err)
	}
	if got, err := r.AskHelper(caller.ID, helperGeminiHelper, "world knowledge"); err != nil || got["status"] != "queued" {
		t.Fatalf("Gemini helper was affected by GPT switch: %+v err=%v", got, err)
	}
}

func TestHelperGrantConfirmationRejectsNegationAndQuestions(t *testing.T) {
	for _, text := range []string{"不同意", "不可以追加", "不允许", "不要追加", "可以追加吗？", "是否批准", "don't allow", "approve?"} {
		if explicitHelperGrantConfirmation(text) {
			t.Fatalf("negative or question accepted as confirmation: %q", text)
		}
	}
	for _, text := range []string{"同意追加两次", "批准这个请求", "可以追加", "yes, grant it"} {
		if !explicitHelperGrantConfirmation(text) {
			t.Fatalf("explicit approval rejected: %q", text)
		}
	}
}
