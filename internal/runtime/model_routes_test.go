package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func routeFixture(t *testing.T) *Engine {
	return routeFixtureWithRunner(t, true, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "ok", nil
	})
}

func routeFixtureWithRunner(t *testing.T, stream bool, run Runner) *Engine {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	for _, profile := range []string{"primary", "backup-a", "backup-b"} {
		cfg.Models[profile] = settings.Model{ProviderID: "fixture", Name: profile, Stream: stream, Window: 256}
	}
	solver := cfg.Agents["solver"]
	solver.Model = "primary"
	solver.BackupModels = []string{"backup-a", "backup-b"}
	solver.Effort = "max"
	solver.Window = 256
	cfg.Agents["solver"] = solver
	p, err := project.Create(cfg.Root, "route-fixture", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	r, err := Open(t.Context(), p, cfg, run)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r
}

func newSolver(t *testing.T, r *Engine) project.Session {
	t.Helper()
	if _, _, err := r.Import(project.Input{Name: "route-challenge"}); err != nil {
		t.Fatal(err)
	}
	challenges, err := r.P.Challenges()
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.P.NewSession(challenges[0].ID, r.P.Info.MainID, "solver")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func failModel(t *testing.T, r *Engine, s project.Session, profile string, count int) bool {
	t.Helper()
	switched := false
	for range count {
		var changed bool
		var err error
		changed, err = r.recordModelResult(s, profile, agent.ModelRequestResult{
			Status: "failed", UpstreamFailure: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		switched = switched || changed
	}
	return switched
}

func assignedProfile(t *testing.T, r *Engine, s project.Session) string {
	t.Helper()
	_, profile, err := r.modelAssignment(s, "")
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestModelRouteSwitchesNewAndFailedSessionsWithoutMovingOldOnes(t *testing.T) {
	r := routeFixture(t)
	failing := newSolver(t, r)
	unaffected := newSolver(t, r)
	if got := assignedProfile(t, r, failing); got != "primary" {
		t.Fatalf("failing profile=%q", got)
	}
	if got := assignedProfile(t, r, unaffected); got != "primary" {
		t.Fatalf("unaffected profile=%q", got)
	}

	runCtx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	r.mu.Lock()
	r.active[unaffected.ID] = runningTurn{session: unaffected, cancel: cancel, profile: "primary"}
	r.active[failing.ID] = runningTurn{session: failing, cancel: func(error) {}, profile: "primary"}
	r.mu.Unlock()

	if !failModel(t, r, failing, "primary", modelFailureThreshold) {
		t.Fatal("fifth upstream failure did not switch route")
	}
	r.mu.Lock()
	unaffectedRunning := r.active[unaffected.ID].profile
	failingRunning := r.active[failing.ID].profile
	r.mu.Unlock()
	if runCtx.Err() != nil {
		t.Fatal("unaffected running Session was cancelled")
	}
	if unaffectedRunning != "primary" {
		t.Fatalf("unaffected running profile=%q", unaffectedRunning)
	}
	if failingRunning != "backup-a" {
		t.Fatalf("failing running profile=%q", failingRunning)
	}
	if got := assignedProfile(t, r, unaffected); got != "primary" {
		t.Fatalf("existing unaffected Session moved to %q", got)
	}
	if got := assignedProfile(t, r, failing); got != "backup-a" {
		t.Fatalf("failed Session did not advance: %q", got)
	}
	fresh := newSolver(t, r)
	if got := assignedProfile(t, r, fresh); got != "backup-a" {
		t.Fatalf("new Session profile=%q, want backup-a", got)
	}
	switches, err := r.ActiveModelSwitches()
	if err != nil || len(switches) != 1 || switches[0].Role != "solver" || switches[0].Profile != "backup-a" {
		t.Fatalf("switches=%+v err=%v", switches, err)
	}
}

func TestModelRouteSuccessResetsConsecutiveFailures(t *testing.T) {
	r := routeFixture(t)
	s := newSolver(t, r)
	assignedProfile(t, r, s)
	if failModel(t, r, s, "primary", 4) {
		t.Fatal("route switched before threshold")
	}
	if _, err := r.recordModelResult(s, "primary", agent.ModelRequestResult{Status: "completed"}); err != nil {
		t.Fatal(err)
	}
	if failModel(t, r, s, "primary", 4) {
		t.Fatal("successful request did not reset consecutive failures")
	}
	if !failModel(t, r, s, "primary", 1) {
		t.Fatal("new failure streak did not trigger at five")
	}
}

func TestConcurrentSessionsAdvanceRoleRouteOnlyOnce(t *testing.T) {
	r := routeFixture(t)
	first, second := newSolver(t, r), newSolver(t, r)
	assignedProfile(t, r, first)
	assignedProfile(t, r, second)
	for _, s := range []project.Session{first, second} {
		if failModel(t, r, s, "primary", modelFailureThreshold-1) {
			t.Fatal("route switched before threshold")
		}
	}
	var wg sync.WaitGroup
	results := make(chan bool, 2)
	errs := make(chan error, 2)
	for _, s := range []project.Session{first, second} {
		wg.Add(1)
		go func(s project.Session) {
			defer wg.Done()
			changed, err := r.recordModelResult(s, "primary", agent.ModelRequestResult{
				Status: "failed", UpstreamFailure: true,
			})
			results <- changed
			errs <- err
		}(s)
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	changed := 0
	for value := range results {
		if value {
			changed++
		}
	}
	if changed != 2 {
		t.Fatalf("changed Session routes=%d, want both", changed)
	}
	var active int
	if err := r.P.DB.QueryRow("SELECT active_index FROM model_routes WHERE role='solver'").Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 1 {
		t.Fatalf("active index=%d, concurrent reports skipped a backup", active)
	}
	if got := assignedProfile(t, r, first); got != "backup-a" {
		t.Fatalf("first=%q", got)
	}
	if got := assignedProfile(t, r, second); got != "backup-a" {
		t.Fatalf("second=%q", got)
	}
}

func TestBackupFailuresAdvanceToNextBackupAndHealthRestoresOnlyFailedSessions(t *testing.T) {
	r := routeFixture(t)
	failing := newSolver(t, r)
	old := newSolver(t, r)
	assignedProfile(t, r, failing)
	assignedProfile(t, r, old)
	failModel(t, r, failing, "primary", modelFailureThreshold)
	failModel(t, r, failing, "backup-a", modelFailureThreshold)
	if got := assignedProfile(t, r, failing); got != "backup-b" {
		t.Fatalf("profile after second backup failure=%q", got)
	}
	fresh := newSolver(t, r)
	if got := assignedProfile(t, r, fresh); got != "backup-b" {
		t.Fatalf("new Session profile=%q", got)
	}
	probed := []string{}
	r.modelProbe = func(_ context.Context, cfg agent.Config) error {
		probed = append(probed, cfg.Model)
		return nil
	}
	if err := r.processModelHealth(t.Context(), time.Now().Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(probed) == 0 || probed[0] != "primary" {
		t.Fatalf("health probe order=%v", probed)
	}
	if got := assignedProfile(t, r, failing); got != "primary" {
		t.Fatalf("failed Session did not recover: %q", got)
	}
	if got := assignedProfile(t, r, fresh); got != "primary" {
		t.Fatalf("new backup Session did not recover: %q", got)
	}
	if got := assignedProfile(t, r, old); got != "primary" {
		t.Fatalf("old Session changed: %q", got)
	}
	switches, err := r.ActiveModelSwitches()
	if err != nil || len(switches) != 0 {
		t.Fatalf("switches after recovery=%+v err=%v", switches, err)
	}
}

func TestFailedHealthProbeDoesNotChangeFailuresOrRoute(t *testing.T) {
	r := routeFixture(t)
	s := newSolver(t, r)
	assignedProfile(t, r, s)
	failModel(t, r, s, "primary", modelFailureThreshold)
	before := 0
	if err := r.P.DB.QueryRow("SELECT consecutive FROM session_model_routes WHERE session_id=?", s.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	r.modelProbe = func(context.Context, agent.Config) error { return errors.New("unavailable") }
	if err := r.processModelHealth(t.Context(), time.Now().Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var active, after int
	if err := r.P.DB.QueryRow("SELECT active_index FROM model_routes WHERE role='solver'").Scan(&active); err != nil {
		t.Fatal(err)
	}
	if err := r.P.DB.QueryRow("SELECT consecutive FROM session_model_routes WHERE session_id=?", s.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if active != 1 || after != before {
		t.Fatalf("active=%d consecutive=%d, want 1 and %d", active, after, before)
	}
}

func TestFifthProviderFailureRetriesSameTurnOnBackup(t *testing.T) {
	var primaryCalls, backupCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if body.Model == "backup-a" {
			backupCalls.Add(1)
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"recovered on backup"},"finish_reason":"stop"}]}`)
			return
		}
		primaryCalls.Add(1)
		http.Error(w, "primary unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	r := routeFixtureWithRunner(t, false, agent.RunLocal)
	for _, profile := range []string{"primary", "backup-a", "backup-b"} {
		model := r.Config.Models[profile]
		model.ProviderID = "replay"
		model.Name = profile
		r.Config.Models[profile] = model
	}
	r.Config.Providers["replay"] = settings.Provider{
		Protocol: "openai", BaseURL: server.URL + "/v1",
	}
	r.retrySleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	s := newSolver(t, r)
	if _, err := r.Send(s.ID, "work"); err != nil {
		t.Fatal(err)
	}
	waitTurnStatus(t, r, s.ID, "completed")
	if primaryCalls.Load() != modelFailureThreshold || backupCalls.Load() != 1 {
		t.Fatalf("primary=%d backup=%d", primaryCalls.Load(), backupCalls.Load())
	}
	if got := assignedProfile(t, r, s); got != "backup-a" {
		t.Fatalf("profile=%q", got)
	}
}

func TestHealthProbeIsSharedAcrossRolesUsingSameProfile(t *testing.T) {
	r := routeFixture(t)
	for _, role := range []string{"main", "solver"} {
		value := r.Config.Agents[role]
		value.Model = "primary"
		value.BackupModels = []string{"backup-a"}
		r.Config.Agents[role] = value
		if _, err := r.P.DB.Exec(`UPDATE model_routes SET active_index=1,next_health_ms=1 WHERE role=?`, role); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	r.modelProbe = func(context.Context, agent.Config) error {
		calls.Add(1)
		return errors.New("still unavailable")
	}
	if err := r.processModelHealth(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("health probes=%d, want one shared probe", calls.Load())
	}
}
