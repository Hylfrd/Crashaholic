package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestRecentHistoryLabelsLegacySolverContinuationAsSystem(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "history-labels", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r, err := OpenPaused(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "ok", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	c, _, err := p.Import(project.Input{Name: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.NewSession(c.ID, "", "solver")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := p.DB.Exec(`INSERT INTO turns(session_id,message,status,queued_ms,request_key)
 VALUES(?,'旧版宿主续跑','queued',?,NULL),
       (?,'用户输入','queued',?,'user:fixture'),
       (?,'新宿主续跑','queued',?,'system:maintain:fixture')`,
		s.ID, now, s.ID, now+1, s.ID, now+2); err != nil {
		t.Fatal(err)
	}
	rows, err := p.RecentHistory(s.ID, "Solver", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("history=%+v", rows)
	}
	if rows[0].Label != "系统" || rows[1].Label != "你" || rows[2].Label != "系统" {
		t.Fatalf("unexpected labels: %q %q %q", rows[0].Label, rows[1].Label, rows[2].Label)
	}
}
