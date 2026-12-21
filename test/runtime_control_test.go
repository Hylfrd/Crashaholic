package test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

func fixtureRuntime(t *testing.T, run rt.Runner) *rt.Runtime {
	t.Helper()
	cfg, e := settings.Load(t.TempDir())
	check(t, e)
	cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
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
	_, e = r.Send("main", "hello")
	check(t, e)
	if v := receiveTurn(t, starts); v.Role != "main" {
		t.Fatal("Main must stay responsive")
	}
	check(t, r.Pause(false))
	if v := receiveTurn(t, starts); v.Role != "solver" {
		t.Fatal("queued solver did not start")
	}
	check(t, r.SetSolverLimit(c.ID, 2))
	if v := receiveTurn(t, starts); v.ID != orig.ID || !strings.Contains(v.Message, "暂停") {
		t.Fatalf("lost paused session: %s %s", v.ID, v.Message)
	}
}

func TestParentReportAndIdleOwner(t *testing.T) {
	starts := make(chan agent.LocalTurn, 30)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		return "fixture-result", nil
	})
	_, _, e := r.Import(project.Input{Name: "one"})
	check(t, e)
	triage := receiveTurn(t, starts)
	cmd, e := r.Delegate(triage.ID, "command", "review")
	check(t, e)
	if receiveTurn(t, starts).ID != cmd.ID || receiveTurn(t, starts).ID != triage.ID {
		t.Fatal("missing command report")
	}
	solver, e := r.Delegate(cmd.ID, "solver", "check")
	check(t, e)
	if receiveTurn(t, starts).ID != solver.ID {
		t.Fatal("missing solver")
	}
	report := receiveTurn(t, starts)
	if report.ID != cmd.ID || !strings.Contains(report.Message, solver.ID) || !strings.Contains(report.Message, "fixture-result") {
		t.Fatal("child result not forwarded")
	}
	if receiveTurn(t, starts).ID != triage.ID {
		t.Fatal("missing triage handoff")
	}
	if idle := receiveTurn(t, starts); idle.ID != cmd.ID || !strings.Contains(idle.Message, "仍未完成") {
		t.Fatal("no responsible owner")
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

func TestHumanIntervention(t *testing.T) {
	starts := make(chan agent.LocalTurn, 10)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if v.Role == "triage" && !strings.Contains(v.Message, "new input") {
			return "", &agent.ResearchIncompleteError{Status: "blocked", Detail: "missing file"}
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
	if status["challenges"].([]map[string]any)[0]["control"].(rt.ChallengeControl).Reason != "needs_human" {
		t.Fatal("missing reason")
	}
	check(t, r.ControlChallenge(c.ID, "resume", "new input"))
	if receiveTurn(t, starts).ID != triage.ID {
		t.Fatal("owner was replaced")
	}
}
