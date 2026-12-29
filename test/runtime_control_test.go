package test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	rt "github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func fixtureConfig(t *testing.T) settings.Config {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	check(t, err)
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	return cfg
}

func fixtureRuntime(t *testing.T, run rt.Runner) *rt.Runtime {
	t.Helper()
	cfg := fixtureConfig(t)
	p, e := project.Create(cfg.Root, "controls", "manual")
	check(t, e)
	t.Cleanup(func() { p.Close() })
	r, e := rt.Open(t.Context(), p, cfg, run)
	check(t, e)
	t.Cleanup(r.Close)
	return r
}

func receiveTurn(t *testing.T, ch <-chan agent.LocalTurn) agent.LocalTurn {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(6 * time.Second):
		t.Fatal("missing expected turn")
		return agent.LocalTurn{}
	}
}

func TestScopeAndResume(t *testing.T) {
	starts := make(chan agent.LocalTurn, 30)
	run := func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if v.Role == "solver" {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "ok", nil
	}
	r := fixtureRuntime(t, run)
	c, _, e := r.Import(project.Input{Name: "one"})
	check(t, e)
	a := receiveTurn(t, starts)
	check(t, r.SetSolverLimit(c.ID, 1))
	s, e := r.Delegate(a.ID, "solver", "first")
	check(t, e)
	orig := receiveTurn(t, starts)
	if orig.ID != s.ID {
		t.Fatal("wrong first solver")
	}
	_, e = r.Delegate(a.ID, "solver", "second")
	check(t, e)
	other, _, e := r.Import(project.Input{Name: "two"})
	check(t, e)
	b := receiveTurn(t, starts)
	if b.Role != "triage" {
		t.Fatal("solver cap did not allow another challenge to run")
	}
	for _, tool := range orig.Tools {
		if tool.Name() != "send_message" {
			continue
		}
		send := func(id string) bool {
			args, _ := json.Marshal(map[string]string{"session_id": id, "message": "note"})
			result, e := tool.Call(t.Context(), args, nil)
			check(t, e)
			return !result.IsError
		}
		if send(b.ID) || !send(a.ID) {
			t.Fatal("routing failed")
		}
	}
	if v := receiveTurn(t, starts); v.ID != a.ID || !strings.Contains(v.Message, s.ID) {
		t.Fatal("missing sender identity")
	}
	check(t, r.ControlChallenge(other.ID, "cancel", "test"))
	check(t, r.ControlChallenge(c.ID, "pause", ""))
	check(t, r.Pause(true))
	check(t, r.ControlChallenge(c.ID, "resume", ""))
	check(t, r.Pause(false))
	if v := receiveTurn(t, starts); v.ID != orig.ID || !strings.Contains(v.Message, "暂停") {
		t.Fatalf("expected suspended solver, got %s %s", v.ID, v.Message)
	}
	check(t, r.SetSolverLimit(c.ID, 2))
	if v := receiveTurn(t, starts); v.ID == orig.ID || v.Role != "solver" {
		t.Fatal("queued solver did not start")
	}
}

func TestRejectedCandidateCreatesCommandOnce(t *testing.T) {
	starts := make(chan agent.LocalTurn, 20)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if v.Role == "solver" || v.Role == "command" {
			<-ctx.Done()
		}
		return "", ctx.Err()
	})
	wp := false
	check(t, r.Configure("", "", "", &wp))
	c, _, e := r.Import(project.Input{Name: "demo"})
	check(t, e)
	triage := receiveTurn(t, starts)
	s, e := r.Delegate(triage.ID, "solver", "review")
	check(t, e)
	receiveTurn(t, starts)
	f, _, e := r.Report(s.ID, "example")
	check(t, e)
	snapshot, e := r.Status()
	check(t, e)
	if got := snapshot["challenges"].([]map[string]any)[0]["task_state"]; got != "waiting_verdict" {
		t.Fatalf("pending candidate reported as %v", got)
	}
	if _, err := r.Delegate(triage.ID, "solver", "review"); err == nil || !strings.Contains(err.Error(), "等待候选判定") {
		t.Fatalf("expected a verdict hold, got %v", err)
	}
	check(t, r.P.SetFlagStatus(f.ID, "REJECTED", "test"))
	got := map[string]bool{}
	for len(got) < 2 {
		v := receiveTurn(t, starts)
		if !strings.Contains(v.Message, f.ID) {
			t.Fatalf("wrong receipt %s", v.Message)
		}
		got[v.Role] = true
	}
	if !got["main"] || !got["command"] {
		t.Fatal(got)
	}
	all, e := r.P.Sessions(c.ID)
	check(t, e)
	if len(all) != 3 {
		t.Fatal("missing or duplicate Command")
	}
}

func TestBlockedReportDoesNotPauseTask(t *testing.T) {
	starts := make(chan agent.LocalTurn, 10)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if v.Role == "triage" && !strings.Contains(v.Message, "new input") {
			return "", &agent.TurnIncompleteError{Status: "blocked", Detail: "missing file"}
		}
		return "ok", nil
	})
	c, _, e := r.Import(project.Input{Name: "demo"})
	check(t, e)
	triage := receiveTurn(t, starts)
	if main := receiveTurn(t, starts); main.Role != "main" || !strings.Contains(main.Message, "missing file") {
		t.Fatal("missing Main notification")
	}
	status, e := r.Status()
	check(t, e)
	item := status["challenges"].([]map[string]any)[0]
	ctrl := item["control"].(rt.ChallengeControl)
	if ctrl.Reason != "" || ctrl.Paused || item["task_state"] != "blocked" || item["sessions"].([]rt.SessionState)[0].State != "blocked" {
		t.Fatalf("turn assessment changed task controls: %+v", item)
	}
	check(t, r.ControlChallenge(c.ID, "resume", "new input"))
	if receiveTurn(t, starts).ID != triage.ID {
		t.Fatal("owner was replaced")
	}
}

// Hold both cancelled workers inside their cleanup. Toggle repeatedly while
// they are still alive; no worker may overlap or lose its queue identity.
func TestRapidProjectToggle(t *testing.T) {
	started := make(chan agent.LocalTurn, 20)
	draining := make(chan string, 20)
	release := make(chan struct{})
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		started <- v
		<-ctx.Done()
		draining <- v.ID
		<-release
		return "", ctx.Err()
	})
	var once sync.Once
	done := func() { once.Do(func() { close(release) }) }
	defer done()
	_, err := r.SendFiles("main", "attachment", []project.Upload{{Name: "note.txt", Data: []byte("ok")}})
	check(t, err)
	first := receiveTurn(t, started)
	_, _, err = r.Import(project.Input{Name: "example"})
	check(t, err)
	second := receiveTurn(t, started)
	check(t, r.TogglePause())
	for range 2 {
		select {
		case <-draining:
		case <-time.After(4 * time.Second):
			t.Fatal("P did not cancel both workers")
		}
	}
	for range 20 {
		check(t, r.TogglePause())
	}
	_, err = r.SendFiles("main", "follow-up", nil)
	check(t, err)
	o, err := r.Options()
	check(t, err)
	running, queued, err := r.P.TurnCounts()
	check(t, err)
	if !o.Paused || running != 0 || queued != 3 {
		t.Fatalf("paused=%t, running=%d queued=%d", o.Paused, running, queued)
	}
	check(t, r.TogglePause())
	select {
	case <-started:
		t.Fatal("overlapping workers")
	case <-time.After(50 * time.Millisecond):
	}
	done()
	want := map[string]string{first.ID: first.Message, second.ID: second.Message}
	for range 2 {
		v := receiveTurn(t, started)
		original, ok := want[v.ID]
		if !ok || !strings.Contains(v.Message, original) {
			t.Fatalf("wrong continuation %s", v.ID)
		}
		delete(want, v.ID)
	}
	running, queued, err = r.P.TurnCounts()
	check(t, err)
	if running != 2 || queued != 1 {
		t.Fatalf("running=%d queued=%d", running, queued)
	}
}

// Historical sessions do not consume slots. Triage and Command share one
// per-challenge pool even when they dispatch independently.
func TestSolverConcurrencyAcrossParents(t *testing.T) {
	started := make(chan agent.LocalTurn, 32)
	release := make(chan struct{})
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		if v.Role == "solver" {
			started <- v
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-release:
			}
		}
		return "done", nil
	})
	c, _, err := r.Import(project.Input{Name: "concurrency"})
	check(t, err)
	sessions, err := r.P.Sessions(c.ID)
	check(t, err)
	triage := sessions[0]
	command, err := r.Delegate(triage.ID, "command", "coordinate")
	check(t, err)
	for i := range 6 {
		_, err = r.Delegate([]string{triage.ID, command.ID}[i%2], "solver", "fixture")
		check(t, err)
	}
	seen := map[string]bool{}
	for i := range 6 {
		if i >= 4 {
			select {
			case <-started:
				t.Fatal("more than four simultaneous solvers")
			case <-time.After(50 * time.Millisecond):
			}
			release <- struct{}{}
		}
		v := receiveTurn(t, started)
		if seen[v.ID] {
			t.Fatal("reused a finished solver for a new assignment")
		}
		seen[v.ID] = true
	}
}

func TestResumeAfterServiceRestart(t *testing.T) {
	cfg := fixtureConfig(t)
	p, err := project.Create(cfg.Root, "restart", "manual")
	check(t, err)
	defer p.Close()
	started := make(chan agent.LocalTurn, 8)
	run := func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		started <- turn
		<-ctx.Done()
		return "", ctx.Err()
	}
	r, err := rt.OpenPaused(t.Context(), p, cfg, run)
	check(t, err)
	id, err := r.SendFiles("main", "original", []project.Upload{{Name: "note.txt", Data: []byte("ok")}})
	check(t, err)
	main := receiveTurn(t, started)
	_, _, err = r.Import(project.Input{Name: "restart"})
	check(t, err)
	child := receiveTurn(t, started)
	r.Close()

	// Main closed cleanly; simulate a crash before the child's final write.
	_, err = p.DB.Exec("UPDATE turns SET status='running',finished_ms=NULL,result='' WHERE session_id=?", child.ID)
	check(t, err)
	r, err = rt.OpenPaused(t.Context(), p, cfg, run)
	check(t, err)
	defer r.Close()
	running, queued, err := p.TurnCounts()
	check(t, err)
	if running != 0 || queued != 0 {
		t.Fatal("service restarted work before P")
	}
	check(t, r.TogglePause())
	want := map[string]string{main.ID: main.Message, child.ID: child.Message}
	for range 2 {
		v := receiveTurn(t, started)
		msg, ok := want[v.ID]
		if !ok || !strings.Contains(v.Message, msg) {
			t.Fatalf("wrong continuation: %s", v.ID)
		}
		delete(want, v.ID)
	}
	var count int
	check(t, p.DB.QueryRow("SELECT count(*) FROM turns WHERE status='running' AND finished_ms IS NULL AND result='' AND (id=? OR session_id=?)", id, child.ID).Scan(&count))
	if count != 2 {
		t.Fatal("restart lost the original turn or retained a stale result")
	}
}

func TestServiceColdStartHoldsQueue(t *testing.T) {
	t.Run("manual", func(t *testing.T) {
		cfg := fixtureConfig(t)
		p, err := project.Create(cfg.Root, "saved", "manual")
		check(t, err)
		defer p.Close()
		turns := make(chan agent.LocalTurn, 6)
		run := func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
			turns <- turn
			return "done", nil
		}
		r, err := rt.OpenPaused(t.Context(), p, cfg, run)
		check(t, err)
		r.Close()
		_, err = p.DB.Exec("UPDATE options SET paused=0")
		check(t, err)
		_, err = p.DB.Exec("INSERT INTO turns(session_id,message,queued_ms,request_key) VALUES(?,?,?,?)", p.Info.MainID, "old", 1, "user:before")
		check(t, err)
		r, err = rt.OpenPaused(t.Context(), p, cfg, run)
		check(t, err)
		defer r.Close()
		o, err := r.Options()
		check(t, err)
		if !o.Paused || r.Pause(false) == nil {
			t.Fatal("manual service cold start was not held for operator")
		}
		_, err = r.SendFiles("main", "new", nil)
		check(t, err)
		if v := receiveTurn(t, turns); v.Message != "new" {
			t.Fatalf("replayed manual queue while paused: %q", v.Message)
		}
		if o, err := r.Options(); err != nil || o.Paused {
			t.Fatal("operator message did not start manual project", err)
		}
		if v := receiveTurn(t, turns); v.Message != "old" {
			t.Fatal("lost queued manual message")
		}
	})
	t.Run("automatic preserves window state", func(t *testing.T) {
		cfg := fixtureConfig(t)
		p, err := project.Create(cfg.Root, "saved-auto", "auto")
		check(t, err)
		defer p.Close()
		turns := make(chan agent.LocalTurn, 6)
		run := func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
			turns <- turn
			return "done", nil
		}
		r, err := rt.OpenPaused(t.Context(), p, cfg, run)
		check(t, err)
		r.Close()
		_, err = p.DB.Exec("UPDATE options SET paused=0,manual_start=0,server='fixture',start_ms=?,end_ms=?",
			time.Now().Add(-time.Hour).UnixMilli(), time.Now().Add(time.Hour).UnixMilli())
		check(t, err)
		_, err = p.DB.Exec("INSERT INTO turns(session_id,message,queued_ms,request_key) VALUES(?,?,?,?)", p.Info.MainID, "old", 1, "user:before")
		check(t, err)
		r, err = rt.OpenPaused(t.Context(), p, cfg, run)
		check(t, err)
		defer r.Close()
		o, err := r.Options()
		check(t, err)
		if o.Paused || !o.InWindow("auto") {
			t.Fatalf("automatic cold start did not preserve active window: %+v", o)
		}
		if v := receiveTurn(t, turns); v.Message != "old" {
			t.Fatalf("automatic cold start lost queued message: %q", v.Message)
		}
	})
	t.Run("automatic preserves manual close", func(t *testing.T) {
		cfg := fixtureConfig(t)
		p, err := project.Create(cfg.Root, "saved-auto-paused", "auto")
		check(t, err)
		defer p.Close()
		r, err := rt.OpenPaused(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
			return "done", nil
		})
		check(t, err)
		r.Close()
		_, err = p.DB.Exec("UPDATE options SET paused=1,manual_start=0,server='fixture',start_ms=?,end_ms=?",
			time.Now().Add(-time.Hour).UnixMilli(), time.Now().Add(time.Hour).UnixMilli())
		check(t, err)
		r, err = rt.OpenPaused(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
			return "done", nil
		})
		check(t, err)
		defer r.Close()
		o, err := r.Options()
		check(t, err)
		if !o.Paused || o.InWindow("auto") {
			t.Fatalf("automatic cold start cleared manual close: %+v", o)
		}
	})
}

func TestBlockedChildIsLocal(t *testing.T) {
	turns := make(chan agent.LocalTurn, 10)
	stopped := make(chan struct{})
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		turns <- v
		if v.Role == "solver" {
			if strings.HasSuffix(v.Message, "missing") {
				return "", &agent.TurnIncompleteError{Status: "blocked", Detail: "missing file"}
			}
			<-ctx.Done()
			close(stopped)
			return "", ctx.Err()
		}
		return "ok", nil
	})
	c, _, err := r.Import(project.Input{Name: "sample"})
	check(t, err)
	parent := receiveTurn(t, turns)
	_, err = r.Delegate(parent.ID, "solver", "independent")
	check(t, err)
	receiveTurn(t, turns)
	_, err = r.Delegate(parent.ID, "solver", "missing")
	check(t, err)
	receiveTurn(t, turns)
	next := receiveTurn(t, turns)
	if next.ID != parent.ID || !strings.Contains(next.Message, "missing file") {
		t.Fatal("child block did not reach parent")
	}
	var reason string
	check(t, r.P.DB.QueryRow("SELECT reason FROM challenge_control WHERE challenge_id=?", c.ID).Scan(&reason))
	if reason != "" {
		t.Fatal("child halted whole project")
	}
	select {
	case <-stopped:
		t.Fatal("cancelled unrelated member")
	default:
	}
}
