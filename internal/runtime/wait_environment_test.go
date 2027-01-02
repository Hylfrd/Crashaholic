package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestWaitForEnvironmentParksChallengeAndStopsMaintenance(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "wait-environment", "manual")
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

	c, _, err := r.Import(project.Input{Name: "wait-env", Description: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := p.Sessions(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	sessionID := ""
	for _, session := range sessions {
		if session.Role == "triage" {
			sessionID = session.ID
			break
		}
	}
	if sessionID == "" {
		t.Fatal("missing triage session")
	}
	got, err := r.WaitForEnvironment(sessionID, "平台环境配额暂不可用")
	if err != nil {
		t.Fatal(err)
	}
	if got["status"] != ReasonWaitingEnvironment {
		t.Fatalf("response=%+v", got)
	}
	inbox, err := r.Inbox(0)
	if err != nil {
		t.Fatal(err)
	}
	notified := false
	for _, event := range inbox {
		if event.Kind == "challenge_waiting_environment" && event.ChallengeID == c.ID {
			notified = true
		}
	}
	if !notified {
		t.Fatalf("Main inbox did not receive waiting-environment notice: %+v", inbox)
	}
	control, err := r.control(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if control.Reason != ReasonWaitingEnvironment || control.Detail == "" {
		t.Fatalf("control=%+v", control)
	}
	team, err := r.team(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotState := control.taskState(c.Version, team); gotState != ReasonWaitingEnvironment {
		t.Fatalf("task state=%q", gotState)
	}
	now := time.Now().UnixMilli()
	if _, err := p.DB.Exec(`UPDATE turns SET status='completed',result='fixture',started_ms=?,finished_ms=? WHERE session_id=?`, now, now, sessionID); err != nil {
		t.Fatal(err)
	}

	if err := r.PauseFromUI(false); err != nil {
		t.Fatal(err)
	}
	if err := r.maintain(); err != nil {
		t.Fatal(err)
	}
	var maintenance int
	if err := p.DB.QueryRow(`SELECT count(*) FROM turns WHERE session_id=? AND request_key LIKE 'system:maintain:%'`, sessionID).Scan(&maintenance); err != nil {
		t.Fatal(err)
	}
	if maintenance != 0 {
		t.Fatalf("maintain queued %d continuation turns while waiting for environment", maintenance)
	}

	if err := r.ControlChallenge(c.ID, "resume", "环境现在可用"); err != nil {
		t.Fatal(err)
	}
	control, err = r.control(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if control.Reason != "" {
		t.Fatalf("resume did not clear waiting state: %+v", control)
	}
	var systemResume int
	if err := p.DB.QueryRow(`SELECT count(*) FROM turns WHERE session_id=? AND request_key LIKE 'system:resume:%'`, sessionID).Scan(&systemResume); err != nil {
		t.Fatal(err)
	}
	if systemResume != 1 {
		t.Fatalf("resume continuation count=%d", systemResume)
	}
}

func TestMaintainDoesNotWakeIdleTriageForever(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "maintain-loop", "manual")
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
	challenge, _, err := r.Import(project.Input{Name: "idle-triage", Description: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := p.Sessions(challenge.ID)
	if err != nil {
		t.Fatal(err)
	}
	sessionID := ""
	for _, session := range sessions {
		if session.Role == "triage" {
			sessionID = session.ID
			break
		}
	}
	if sessionID == "" {
		t.Fatalf("triage sessions=%+v", sessions)
	}
	now := time.Now().UnixMilli()
	if _, err := p.DB.Exec(`UPDATE turns SET status='completed',result='fixture',started_ms=?,finished_ms=? WHERE session_id=?`,
		now-60_000, now-60_000, sessionID); err != nil {
		t.Fatal(err)
	}
	if err := r.PauseFromUI(false); err != nil {
		t.Fatal(err)
	}
	maintenanceCount := func() int {
		var n int
		if err := p.DB.QueryRow(`SELECT count(*) FROM turns WHERE session_id=? AND request_key LIKE 'system:maintain:%'`, sessionID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := r.maintain(); err != nil {
		t.Fatal(err)
	}
	if got := maintenanceCount(); got != 1 {
		t.Fatalf("first maintenance count=%d, want 1", got)
	}
	if _, err := p.DB.Exec(`UPDATE turns SET status='completed',result='fixture',started_ms=?,finished_ms=?
 WHERE session_id=? AND request_key LIKE 'system:maintain:%'`, now-30_000, now-30_000, sessionID); err != nil {
		t.Fatal(err)
	}
	if err := r.maintain(); err != nil {
		t.Fatal(err)
	}
	if got := maintenanceCount(); got != 1 {
		t.Fatalf("idle maintenance loop queued again: count=%d", got)
	}
	// Any new completed activity re-enables exactly one nudge.
	if _, err := p.DB.Exec(`INSERT INTO turns(session_id,message,status,queued_ms,started_ms,finished_ms,request_key)
 VALUES(?,'peer activity','completed',?,?,?,?)`, sessionID, now-20_000, now-20_000, now-10_000, "peer:fixture-new"); err != nil {
		t.Fatal(err)
	}
	if err := r.maintain(); err != nil {
		t.Fatal(err)
	}
	if got := maintenanceCount(); got != 2 {
		t.Fatalf("new activity did not re-enable maintenance: count=%d", got)
	}
}
