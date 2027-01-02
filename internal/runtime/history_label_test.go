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

func TestFlagProgressEventsAreNotShownInHistoryOrInbox(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "flag-progress-history", "manual")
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
	evidence := `{"flag_count":1,"correct_flag_count":0,"is_completed":false,"total_score":500}`
	if _, err := p.SetFlagProgress(project.FlagProgress{
		ChallengeID: c.ID, Version: c.Version, FlagCount: 1, TotalScore: 500, Evidence: evidence,
	}); err != nil {
		t.Fatal(err)
	}
	var emitted int
	if err := p.DB.QueryRow("SELECT count(*) FROM events WHERE kind='flag_progress'").Scan(&emitted); err != nil || emitted != 0 {
		t.Fatalf("flag progress emitted %d events, err=%v", emitted, err)
	}
	beforeUnread, err := r.unreadCount()
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a legacy row already in the project database. It must remain
	// stored but stay out of the visible transcript, inbox and unread count.
	now := time.Now().UnixMilli()
	if _, err := p.DB.Exec(`INSERT INTO events(created_ms,kind,challenge_id,session_id,detail) VALUES(?,?,?,?,?)`,
		now, "flag_progress", c.ID, "", evidence); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`INSERT INTO events(created_ms,kind,challenge_id,session_id,detail) VALUES(?,?,?,?,?)`,
		now+1, "flag_delivered", c.ID, "", "flag-fixture"); err != nil {
		t.Fatal(err)
	}
	rows, err := p.RecentHistory(p.Info.MainID, "Main", 0)
	if err != nil {
		t.Fatal(err)
	}
	delivered := false
	for _, row := range rows {
		if row.EventKind == "flag_progress" || row.Text == "flag_progress  "+evidence {
			t.Fatalf("flag progress appeared in history: %+v", row)
		}
		if row.EventKind == "flag_delivered" {
			delivered = true
		}
	}
	if !delivered {
		t.Fatalf("real flag notification missing from history: %+v", rows)
	}
	inbox, err := r.Inbox(0)
	if err != nil {
		t.Fatal(err)
	}
	seenDelivered := false
	for _, event := range inbox {
		if event.Kind == "flag_progress" {
			t.Fatalf("flag progress appeared in inbox: %+v", event)
		}
		if event.Kind == "flag_delivered" {
			seenDelivered = true
		}
	}
	if !seenDelivered {
		t.Fatalf("real flag notification missing from inbox: %+v", inbox)
	}
	afterUnread, err := r.unreadCount()
	if err != nil {
		t.Fatal(err)
	}
	if afterUnread != beforeUnread+1 {
		t.Fatalf("unread count=%d want %d (only flag_delivered is visible)", afterUnread, beforeUnread+1)
	}
}
