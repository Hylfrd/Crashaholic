package test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

func TestMainReceivesFlagBeforeWriteup(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	check(t, err)
	cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
	p, err := project.Create(cfg.Root, "manual", "manual")
	check(t, err)
	defer p.Close()

	// Keep the solver running until shutdown. Neither delivery should wait for it.
	started := make(chan agent.LocalTurn)
	run := func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		select {
		case started <- turn:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		if turn.Role == "solver" || turn.Role == "writeup" {
			<-ctx.Done()
		}
		return "", ctx.Err()
	}
	r, err := runtime.Open(t.Context(), p, cfg, run)
	check(t, err)
	defer r.Close()
	next := func(role string) string {
		t.Helper()
		select {
		case turn := <-started:
			if turn.Role != role {
				t.Fatalf("got %s, want %s", turn.Role, role)
			}
			return turn.ID
		case <-time.After(5 * time.Second):
			t.Fatalf("%s was not scheduled", role)
			return ""
		}
	}

	c, _, err := r.Import(project.Input{Name: "example"})
	check(t, err)
	solver, err := r.Delegate(next("triage"), "solver", "review")
	check(t, err)
	if next("solver") != solver.ID {
		t.Fatal("unexpected solver session")
	}
	for i := range 2 {
		f, fresh, err := r.Report(solver.ID, "sample")
		check(t, err)
		if fresh != (i == 0) || f.Status != "DELIVERED" {
			t.Fatalf("unexpected delivery: %+v, fresh=%v", f, fresh)
		}
	}
	inbox, err := r.Inbox(0)
	check(t, err)
	if len(inbox) != 2 || inbox[0].Kind != "flag_found" || inbox[0].Detail != "sample" || inbox[1].Kind != "flag_delivered" {
		t.Fatalf("unexpected main inbox: %+v", inbox)
	}
	check(t, p.PublishWriteup(next("writeup"), "# Result"))
	updates, err := r.Inbox(inbox[1].ID)
	check(t, err)
	if len(updates) != 1 || updates[0].Kind != "writeup_ready" || updates[0].ChallengeID != c.ID {
		t.Fatalf("unexpected follow-up: %+v", updates)
	}
	body, err := os.ReadFile(filepath.Join(c.Dir, "writeup.md"))
	check(t, err)
	if string(body) != "# Result" {
		t.Fatalf("unexpected writeup: %q", body)
	}
}
