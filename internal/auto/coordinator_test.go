package auto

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

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func eventStreamFixture(t *testing.T) settings.Config {
	t.Helper()
	var otherTools atomic.Int32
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
		if message.Method == "tools/call" {
			name, _ := message.Params["name"].(string)
			if name != contest.EventStreamTool {
				otherTools.Add(1)
			}
			result = map[string]any{
				"structuredContent": map[string]any{
					"cursor": "v1:0", "reset": false, "has_more": false, "events": []any{},
				},
				"content": []any{map[string]any{"type": "text", "text": "{}"}},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": *message.ID, "result": result,
		})
	}))
	t.Cleanup(server.Close)
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["fixture"] = contest.Config{URL: server.URL}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	t.Cleanup(func() {
		if otherTools.Load() != 0 {
			t.Errorf("coordinator called %d non-event MCP tools", otherTools.Load())
		}
	})
	return cfg
}

func openAutoRuntime(t *testing.T, cfg settings.Config, run runtime.Runner) (*runtime.Engine, *project.Project) {
	t.Helper()
	p, err := project.Create(cfg.Root, "automatic", "auto")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runtime.OpenPaused(t.Context(), p, cfg, run)
	if err != nil {
		_ = p.Close()
		t.Fatal(err)
	}
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Schedule(time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.Close()
		_ = p.Close()
	})
	return r, p
}

func seedAutoAdmitEvent(t *testing.T, p *project.Project, id, name string, at time.Time) {
	t.Helper()
	event := contest.PlatformEvent{
		ID: "event-" + id, Type: "adapter.arbitrary_new_type", Route: "auto_admit", OccurredAt: at,
		Subject: &contest.EventSubject{Kind: "challenge", ID: id, Name: name},
		Data:    map[string]any{"source": "fixture"},
	}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`INSERT INTO platform_events(
 server,event_id,type,route,challenge_external_id,occurred_ms,ingested_ms,payload)
 VALUES('fixture',?,?,?,?,?,?,?)`, event.ID, event.Type, event.Route, id, at.UnixMilli(), time.Now().UnixMilli(), string(payload)); err != nil {
		t.Fatal(err)
	}
}

func waitAuto(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestCoordinatorConsumesCanonicalEventsAndHonorsCapacity(t *testing.T) {
	cfg := eventStreamFixture(t)
	r, p := openAutoRuntime(t, cfg, func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		if turn.Role == "main" {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "ok", nil
	})
	coordinator, err := New(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Close)
	if _, err := coordinator.SetMaxActive(2); err != nil {
		t.Fatal(err)
	}
	coordinator.Start()
	now := time.Now()
	for i := range 5 {
		seedAutoAdmitEvent(t, p, fmt.Sprintf("case-%02d", i), fmt.Sprintf("Case %d", i), now.Add(time.Duration(i)*time.Millisecond))
	}
	waitAuto(t, "two reserved and three backlog", func() bool {
		var reserved, backlog, batches int
		_ = p.DB.QueryRow(`SELECT
 (SELECT count(*) FROM auto_seen WHERE status='reserved'),
 (SELECT count(*) FROM auto_seen WHERE status='backlog'),
 (SELECT count(*) FROM auto_batch)`).Scan(&reserved, &backlog, &batches)
		return reserved == 2 && backlog == 3 && batches == 1
	})
	status := coordinator.Status()
	if status.BacklogChallenges != 3 || status.ReservedChallenges != 2 || status.EventsConsumed != 5 {
		t.Fatalf("unexpected status: %+v", status)
	}
	if err := coordinator.AllowAutoAdmission("fixture", "rogue", "auto:admit:nope"); err == nil {
		t.Fatal("gate accepted an unreserved candidate")
	}
}

func TestCoordinatorAdmitsNextChallengeWhenActiveSlotIsBlocked(t *testing.T) {
	cfg := eventStreamFixture(t)
	mainStarted := make(chan string, 1)
	r, p := openAutoRuntime(t, cfg, func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		mainStarted <- turn.Message
		<-ctx.Done()
		return "", ctx.Err()
	})
	coordinator, err := New(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Close)
	if _, err := coordinator.SetMaxActive(1); err != nil {
		t.Fatal(err)
	}
	c, _, err := p.Import(project.Input{
		Name: "Blocked", Source: "fixture", ExternalID: "case-blocked", Description: "missing statement",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := p.DB.Exec("INSERT INTO challenge_control(challenge_id) VALUES(?)", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`INSERT INTO sessions(id,role,parent_id,challenge_id,version)
 VALUES('triage-blocked','triage',NULL,?,?)`, c.ID, c.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`INSERT INTO turns(session_id,message,status,result,queued_ms,started_ms,finished_ms,request_key)
 VALUES('triage-blocked','fixture','blocked','missing statement',?,?,?,'fixture:blocked')`, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`INSERT INTO auto_seen(server,external_id,name,status,first_seen_ms,updated_ms)
 VALUES('fixture','case-next','Next','backlog',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	coordinator.Start()

	select {
	case message := <-mainStarted:
		if !strings.Contains(message, "case-next") {
			t.Fatalf("unexpected admitted batch: %s", message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("backlog challenge was not admitted after the only active slot became blocked")
	}
	var status string
	if err := p.DB.QueryRow("SELECT status FROM auto_seen WHERE external_id='case-next'").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "reserved" {
		t.Fatalf("next challenge status=%q, want reserved", status)
	}
}

func TestCoordinatorRefusesManualProject(t *testing.T) {
	cfg := eventStreamFixture(t)
	p, err := project.Create(cfg.Root, "manual", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r, err := runtime.Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "ok", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	if _, err := New(t.Context(), r); err == nil {
		t.Fatal("coordinator was created for a manual project")
	}
}

func TestCoordinatorWaitsForPendingMaterialInsteadOfReleasingBatch(t *testing.T) {
	cfg := eventStreamFixture(t)
	externalID := "case-pending-material"
	mainStarted := make(chan struct{}, 1)
	var p *project.Project
	r, p := openAutoRuntime(t, cfg, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		if turn.Role == "main" && strings.Contains(turn.Message, externalID) {
			mainStarted <- struct{}{}
			now := time.Now().UnixMilli()
			if _, err := p.DB.Exec(`INSERT INTO material_batches(id,server,external_id,payload,status,error,created_ms,updated_ms)
 VALUES('material-1','fixture',?,'{}','running','',?,?)`, externalID, now, now); err != nil {
				return "", err
			}
		}
		return "ok", nil
	})
	coordinator, err := New(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Close)
	if _, err := coordinator.SetMaxActive(1); err != nil {
		t.Fatal(err)
	}
	coordinator.Start()
	seedAutoAdmitEvent(t, p, externalID, "Pending material", time.Now())
	select {
	case <-mainStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("Main intake turn did not start")
	}
	waitAuto(t, "materializing batch state", func() bool {
		var status string
		_ = p.DB.QueryRow("SELECT status FROM auto_batch ORDER BY created_ms DESC LIMIT 1").Scan(&status)
		return status == "materializing"
	})
	var attempts, batches, reservations int
	_ = p.DB.QueryRow(`SELECT
 (SELECT attempts FROM auto_seen WHERE external_id=?),
 (SELECT count(*) FROM auto_batch),
 (SELECT count(*) FROM auto_reservation)`, externalID).Scan(&attempts, &batches, &reservations)
	if attempts != 0 || batches != 1 || reservations != 1 {
		t.Fatalf("pending material was released early: attempts=%d batches=%d reservations=%d", attempts, batches, reservations)
	}
	if _, _, err := r.Import(project.Input{Name: "Pending material", Source: "fixture", ExternalID: externalID}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec("UPDATE material_batches SET status='complete',updated_ms=? WHERE id='material-1'", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	waitAuto(t, "batch completion", func() bool {
		var seen, batch string
		_ = p.DB.QueryRow("SELECT status FROM auto_seen WHERE external_id=?", externalID).Scan(&seen)
		_ = p.DB.QueryRow("SELECT status FROM auto_batch ORDER BY created_ms DESC LIMIT 1").Scan(&batch)
		return seen == "admitted" && batch == "done"
	})
}

func TestCoordinatorRetriesDeferredCandidateUntilRegistration(t *testing.T) {
	cfg := eventStreamFixture(t)
	const externalID = "case-deferred"
	var calls atomic.Int32
	var r *runtime.Engine
	var p *project.Project
	r, p = openAutoRuntime(t, cfg, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		if turn.Role != "main" {
			return "ok", nil
		}
		if calls.Add(1) < 4 {
			return "环境配额仍被占用，本题暂缓登记", nil
		}
		_, _, err := r.Import(project.Input{
			Name: "Deferred", Source: "fixture", ExternalID: externalID, Description: "eventually registered",
		})
		return "已登记", err
	})
	coordinator, err := New(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Close)
	if _, err := coordinator.SetMaxActive(1); err != nil {
		t.Fatal(err)
	}
	coordinator.Start()
	seedAutoAdmitEvent(t, p, externalID, "Deferred", time.Now())

	for attempt := 1; attempt <= 3; attempt++ {
		waitAuto(t, fmt.Sprintf("deferred attempt %d", attempt), func() bool {
			var status string
			var attempts int
			if err := p.DB.QueryRow(`SELECT status,attempts FROM auto_seen WHERE external_id=?`, externalID).
				Scan(&status, &attempts); err != nil {
				return false
			}
			var batch string
			_ = p.DB.QueryRow("SELECT status FROM auto_batch ORDER BY created_ms DESC LIMIT 1").Scan(&batch)
			return status == "backlog" && attempts == attempt && batch == "released"
		})
		if _, err := p.DB.Exec(`UPDATE auto_seen SET updated_ms=0 WHERE external_id=?`, externalID); err != nil {
			t.Fatal(err)
		}
		coordinator.Wake()
	}
	var status string
	var attempts int
	if err := p.DB.QueryRow(`SELECT status,attempts FROM auto_seen WHERE external_id=?`, externalID).
		Scan(&status, &attempts); err != nil {
		t.Fatal(err)
	}
	if status != "backlog" && status != "reserved" || attempts != 3 {
		t.Fatalf("deferred candidate was not retained after three attempts: status=%q attempts=%d", status, attempts)
	}
	if _, err := p.DB.Exec(`UPDATE auto_seen SET updated_ms=0 WHERE external_id=?`, externalID); err != nil {
		t.Fatal(err)
	}
	coordinator.Wake()
	waitAuto(t, "deferred candidate admission", func() bool {
		var seen, batch string
		if err := p.DB.QueryRow(`SELECT status FROM auto_seen WHERE external_id=?`, externalID).Scan(&seen); err != nil {
			return false
		}
		_ = p.DB.QueryRow("SELECT status FROM auto_batch ORDER BY created_ms DESC LIMIT 1").Scan(&batch)
		return seen == "admitted" && batch == "done" && calls.Load() >= 4
	})
}

func TestCoordinatorWaitsForEnvironmentWithoutRetrying(t *testing.T) {
	cfg := eventStreamFixture(t)
	const externalID = "case-waiting-environment"
	var calls atomic.Int32
	var r *runtime.Engine
	var p *project.Project
	r, p = openAutoRuntime(t, cfg, func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		if turn.Role != "main" {
			return "ok", nil
		}
		if !strings.Contains(turn.Message, externalID) {
			return "ok", nil
		}
		if calls.Add(1) == 1 {
			var waitTool string
			for _, candidate := range turn.Tools {
				if candidate.Name() == "wait_for_environment" {
					waitTool = candidate.Name()
					break
				}
			}
			if waitTool == "" {
				return "", fmt.Errorf("auto admission turn did not expose wait_for_environment")
			}
			raw, err := json.Marshal(map[string]string{"external_id": externalID})
			if err != nil {
				return "", err
			}
			for _, candidate := range turn.Tools {
				if candidate.Name() != waitTool {
					continue
				}
				result, err := candidate.Call(ctx, raw, nil)
				if err != nil || result.IsError {
					return "", fmt.Errorf("wait_for_environment failed: err=%v result=%s", err, result.Flatten())
				}
				return "已标记等待环境", nil
			}
		}
		_, _, err := r.Import(project.Input{
			Name: "Waiting environment", Source: "fixture", ExternalID: externalID, Description: "environment became available",
		})
		return "已登记", err
	})
	coordinator, err := New(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Close)
	if _, err := coordinator.SetMaxActive(1); err != nil {
		t.Fatal(err)
	}
	coordinator.Start()
	seedAutoAdmitEvent(t, p, externalID, "Waiting environment", time.Now())

	waitAuto(t, "candidate waiting for environment", func() bool {
		var seen, batch string
		var reservations int
		if err := p.DB.QueryRow("SELECT status FROM auto_seen WHERE external_id=?", externalID).Scan(&seen); err != nil {
			return false
		}
		_ = p.DB.QueryRow("SELECT status FROM auto_batch ORDER BY created_ms DESC LIMIT 1").Scan(&batch)
		_ = p.DB.QueryRow("SELECT count(*) FROM auto_reservation WHERE external_id=?", externalID).Scan(&reservations)
		return seen == "waiting_environment" && batch == "done" && reservations == 0
	})
	// Simulate the cooling period expiring and wake the coordinator. A waiting
	// candidate must remain parked rather than creating another batch.
	if _, err := p.DB.Exec("UPDATE auto_seen SET updated_ms=0 WHERE external_id=?", externalID); err != nil {
		t.Fatal(err)
	}
	coordinator.Wake()
	time.Sleep(120 * time.Millisecond)
	var batches, attempts int
	if err := p.DB.QueryRow("SELECT count(*) FROM auto_batch").Scan(&batches); err != nil {
		t.Fatal(err)
	}
	if err := p.DB.QueryRow("SELECT attempts FROM auto_seen WHERE external_id=?", externalID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if batches != 1 || attempts != 0 {
		t.Fatalf("waiting candidate was retried: batches=%d attempts=%d", batches, attempts)
	}
	status := coordinator.Status()
	if status.WaitingEnvironment != 1 {
		t.Fatalf("waiting environment status=%+v", status)
	}

	// An active-work release makes waiting candidates eligible again.
	if err := coordinator.resetBacklog("fixture", 0); err != nil {
		t.Fatal(err)
	}
	coordinator.Wake()
	waitAuto(t, "waiting candidate admitted after release", func() bool {
		var seen, batch string
		if err := p.DB.QueryRow("SELECT status FROM auto_seen WHERE external_id=?", externalID).Scan(&seen); err != nil {
			return false
		}
		_ = p.DB.QueryRow("SELECT status FROM auto_batch ORDER BY created_ms DESC LIMIT 1").Scan(&batch)
		return seen == "admitted" && batch == "done" && calls.Load() == 2
	})
}

func TestCoordinatorAppliesLatestVisibilityAndAdmitsReReleasedChallenge(t *testing.T) {
	cfg := eventStreamFixture(t)
	const externalID = "case-visibility"
	started := make(chan string, 4)
	r, p := openAutoRuntime(t, cfg, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		started <- turn.Message
		return "deferred", nil
	})
	coordinator, err := New(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Close)
	seedAutoAdmitEvent(t, p, externalID, "Visibility", time.Now().Add(-time.Second))
	hidden := contest.PlatformEvent{
		ID: "hidden-" + externalID, Type: "challenge.hidden", Route: "main",
		OccurredAt: time.Now(), Subject: &contest.EventSubject{Kind: "challenge", ID: externalID, Name: "Visibility"},
	}
	payload, err := json.Marshal(hidden)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := p.DB.Exec(`INSERT INTO platform_events(
 server,event_id,type,route,challenge_external_id,occurred_ms,ingested_ms,processed_ms,payload)
 VALUES('fixture',?,?,?,?,?,?,?,?)`, hidden.ID, hidden.Type, hidden.Route, externalID,
		hidden.OccurredAt.UnixMilli(), now, now, string(payload)); err != nil {
		t.Fatal(err)
	}
	coordinator.Start()
	waitAuto(t, "hidden candidate removed from backlog", func() bool {
		var status string
		var batches int
		_ = p.DB.QueryRow("SELECT status FROM auto_seen WHERE external_id=?", externalID).Scan(&status)
		_ = p.DB.QueryRow("SELECT count(*) FROM auto_batch").Scan(&batches)
		return status == "hidden" && batches == 0
	})
	select {
	case message := <-started:
		t.Fatalf("hidden candidate reached Main: %s", message)
	default:
	}

	released := contest.PlatformEvent{
		ID: "released-" + externalID, Type: "adapter.new_visibility_type", Route: "auto_admit",
		OccurredAt: time.Now().Add(time.Second), Subject: &contest.EventSubject{Kind: "challenge", ID: externalID, Name: "Visibility"},
	}
	payload, err = json.Marshal(released)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`INSERT INTO platform_events(
 server,event_id,type,route,challenge_external_id,occurred_ms,ingested_ms,payload)
 VALUES('fixture',?,?,?,?,?,?,?)`, released.ID, released.Type, released.Route, externalID,
		released.OccurredAt.UnixMilli(), time.Now().UnixMilli()+1, string(payload)); err != nil {
		t.Fatal(err)
	}
	coordinator.Wake()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case message := <-started:
			if strings.Contains(message, externalID) {
				return
			}
		case <-deadline:
			t.Fatal("released visible candidate was not admitted again")
		}
	}
}

func TestAllowAutoAdmissionAllowsEnvironmentUpdateOfExistingChallenge(t *testing.T) {
	cfg := eventStreamFixture(t)
	r, p := openAutoRuntime(t, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "ok", nil
	})
	coordinator, err := New(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Close)
	if _, _, err := p.Import(project.Input{
		Name: "Existing", Source: "fixture", ExternalID: "case-existing", Description: "already admitted",
	}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"auto:env:lease-1", "auto:env-review:review-1", "auto:env-release:lease-1", "auto:admit:old-batch",
	} {
		if err := coordinator.AllowAutoAdmission("fixture", "case-existing", key); err != nil {
			t.Fatalf("existing challenge update from %q was rejected: %v", key, err)
		}
	}
	if err := coordinator.AllowAutoAdmission("fixture", "brand-new", "auto:env:lease-2"); err == nil {
		t.Fatal("brand-new challenge was admitted without an auto batch reservation")
	}
}
