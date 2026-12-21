package test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
)

func TestIdleInterruptedResumeOnce(t *testing.T) {
	starts := make(chan agent.LocalTurn, 4)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if strings.Contains(v.Message, "已恢复") {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "", agent.ErrIncompleteRun
	})
	c, _, err := r.Import(project.Input{Name: "original-turn-only"})
	check(t, err)
	owner := receiveTurn(t, starts)
	deadline := time.Now().Add(4 * time.Second)
	for {
		var status string
		check(t, r.P.DB.QueryRow("SELECT status FROM turns WHERE session_id=?", owner.ID).Scan(&status))
		if status == "interrupted" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected interrupted, got %s", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for range 2 {
		check(t, r.ControlChallenge(c.ID, "resume", ""))
	}
	v := receiveTurn(t, starts)
	if v.ID != owner.ID || strings.Contains(v.Message, "original-turn-only") {
		t.Fatal("replayed original input")
	}
	var count int
	check(t, r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE session_id=?", owner.ID).Scan(&count))
	if count != 2 {
		t.Fatalf("want original plus one recovery, got %d", count)
	}
}

func TestLocalFailureReportsWithoutCancellingSibling(t *testing.T) {
	for _, status := range []string{"timed_out", "failed"} {
		t.Run(status, func(t *testing.T) {
			starts := make(chan agent.LocalTurn, 8)
			siblingStopped := make(chan struct{})
			r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
				starts <- v
				if v.Role == "solver" {
					if strings.Contains(v.Message, "unrelated") {
						<-ctx.Done()
						close(siblingStopped)
						return "", ctx.Err()
					}
					if status == "failed" {
						return "", errors.New("local issue")
					}
					return "", &agent.ResearchIncompleteError{Status: status, Detail: "local issue"}
				}
				return "ok", nil
			})
			_, _, err := r.Import(project.Input{Name: "independent work"})
			check(t, err)
			parent := receiveTurn(t, starts)
			_, err = r.Delegate(parent.ID, "solver", "unrelated")
			check(t, err)
			receiveTurn(t, starts)
			child, err := r.Delegate(parent.ID, "solver", "check")
			check(t, err)
			receiveTurn(t, starts)
			report := receiveTurn(t, starts)
			if report.ID != parent.ID || !strings.Contains(report.Message, child.ID) || !strings.Contains(report.Message, status) {
				t.Fatal("failure not sent to parent")
			}
			select {
			case <-siblingStopped:
				t.Fatal("other turn cancelled")
			default:
			}
		})
	}
}

func TestStallGoesToMainWithoutRequeue(t *testing.T) {
	t.Parallel()
	starts := make(chan agent.LocalTurn, 8)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if v.Role == "main" {
			return "noted", nil
		}
		return "", &agent.ResearchIncompleteError{Status: "stalled", Detail: "no changes"}
	})
	_, _, err := r.Import(project.Input{Name: "stall"})
	check(t, err)
	owner := receiveTurn(t, starts)
	main := receiveTurn(t, starts)
	if main.Role != "main" || !strings.Contains(main.Message, "stalled") {
		t.Fatal("Main was not notified")
	}
	_, err = r.P.DB.Exec("UPDATE turns SET finished_ms=0 WHERE session_id=?", owner.ID)
	check(t, err)
	select {
	case v := <-starts:
		t.Fatalf("unexpected retry: %s", v.Role)
	case <-time.After(1500 * time.Millisecond):
	}
}

func TestCommandStallSurvivesParentReply(t *testing.T) {
	t.Parallel()
	starts := make(chan agent.LocalTurn, 8)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if v.Role == "command" {
			return "", &agent.ResearchIncompleteError{Status: "stalled", Detail: "no changes"}
		}
		return "noted", nil
	})
	c, _, err := r.Import(project.Input{Name: "nested"})
	check(t, err)
	triage := receiveTurn(t, starts)
	cmd, err := r.Delegate(triage.ID, "command", "review")
	check(t, err)
	if receiveTurn(t, starts).ID != cmd.ID || receiveTurn(t, starts).ID != triage.ID {
		t.Fatal("missing parent notification")
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		res, err := r.P.DB.Exec("UPDATE turns SET finished_ms=0 WHERE session_id=? AND status='completed'", triage.ID)
		check(t, err)
		n, err := res.RowsAffected()
		check(t, err)
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("parent did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, err = r.P.DB.Exec("UPDATE turns SET finished_ms=0 WHERE session_id=?", cmd.ID)
	check(t, err)
	select {
	case v := <-starts:
		t.Fatalf("automatic retry of %s", v.Role)
	case <-time.After(1500 * time.Millisecond):
	}
	check(t, r.ControlChallenge(c.ID, "resume", "review now"))
	if v := receiveTurn(t, starts); v.ID != cmd.ID || !strings.Contains(v.Message, "review now") {
		t.Fatal("manual resume failed")
	}
}
