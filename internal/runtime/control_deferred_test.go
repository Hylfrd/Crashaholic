package runtime

import (
	"strings"
	"testing"
	"time"
)

func TestDeferredQueueIdlePersistsAndResumesWhenOtherWorkIsIdle(t *testing.T) {
	r, p := openCollabRuntime(t, "manual")
	unpauseHeld(t, r)
	waiting := importCollabChallenge(t, r, "deferred", "deferred")
	other := importCollabChallenge(t, r, "other", "other")
	if _, err := r.DeferChallenge(waiting.ID, "queue_idle", "用户要求排到后面"); err != nil {
		t.Fatal(err)
	}
	var condition string
	if err := p.DB.QueryRow(`SELECT condition FROM challenge_deferred_actions WHERE challenge_id=? AND satisfied_ms=0`, waiting.ID).Scan(&condition); err != nil || condition != "queue_idle" {
		t.Fatalf("deferred intent not persisted: condition=%q err=%v", condition, err)
	}
	// Keep another work-enabled challenge busy. The deferred challenge must
	// remain paused instead of relying on model memory.
	if _, err := p.DB.Exec(`UPDATE turns SET status='completed' WHERE status IN ('queued','running')`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	otherTriage := triageFor(t, r, other.ID)
	if _, err := p.DB.Exec(`INSERT INTO turns(session_id,message,status,queued_ms,request_key,priority)
 VALUES(?,?,?,?,?,?)`, otherTriage.ID, "still working", "queued", now, "test:busy", 0); err != nil {
		t.Fatal(err)
	}
	if err := r.maintain(); err != nil {
		t.Fatal(err)
	}
	if c, err := r.control(waiting.ID); err != nil || !c.Paused {
		t.Fatalf("deferred challenge resumed while other work was active: %+v err=%v", c, err)
	}
	if _, err := p.DB.Exec(`UPDATE turns SET status='completed',started_ms=?,finished_ms=? WHERE request_key='test:busy'`, now, now); err != nil {
		t.Fatal(err)
	}
	if err := r.maintain(); err != nil {
		t.Fatal(err)
	}
	c, err := r.control(waiting.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Paused || c.Reason != "" {
		t.Fatalf("deferred challenge did not resume after queue became idle: %+v", c)
	}
	var resumed int
	if err := p.DB.QueryRow(`SELECT count(*) FROM turns WHERE session_id=? AND request_key LIKE 'system:resume-deferred:%'`,
		triageFor(t, r, waiting.ID).ID).Scan(&resumed); err != nil || resumed != 1 {
		t.Fatalf("resume notice count=%d err=%v", resumed, err)
	}
}

func TestMaintainParksRejectedCandidateInsteadOfPingPong(t *testing.T) {
	r, p := openCollabRuntime(t, "manual")
	unpauseHeld(t, r)
	c := importCollabChallenge(t, r, "rejected", "rejected")
	triage := triageFor(t, r, c.ID)
	if _, err := p.DB.Exec(`UPDATE turns SET status='completed' WHERE status IN ('queued','running')`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := p.DB.Exec(`INSERT INTO flags(id,session_id,challenge_id,value,status,receipt)
 VALUES(?,?,?,?,'REJECTED','{}')`, "flag-rejected-fixture", triage.ID, c.ID, "flag{wrong}"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`INSERT INTO flag_sources(flag_id,session_id,version) VALUES(?,?,?)`,
		"flag-rejected-fixture", triage.ID, c.Version); err != nil {
		t.Fatal(err)
	}
	// This ordinary completion is new activity, but the only current candidate
	// is already terminal. Maintenance must not start a Triage/Command loop.
	if _, err := p.DB.Exec(`INSERT INTO turns(session_id,message,status,queued_ms,started_ms,finished_ms,request_key)
 VALUES(?,?,?, ?,?,?,?)`, triage.ID, "last activity", "completed", now-1000, now-1000, now-500, "peer:last-activity"); err != nil {
		t.Fatal(err)
	}
	if err := r.maintain(); err != nil {
		t.Fatal(err)
	}
	var maintenance int
	if err := p.DB.QueryRow(`SELECT count(*) FROM turns WHERE session_id=? AND request_key LIKE 'system:maintain:%'`, triage.ID).Scan(&maintenance); err != nil {
		t.Fatal(err)
	}
	if maintenance != 0 {
		t.Fatalf("terminal rejected candidate produced %d maintenance turn(s)", maintenance)
	}
}

func TestDeferredExplicitDoesNotAutoResume(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	unpauseHeld(t, r)
	c := importCollabChallenge(t, r, "explicit", "explicit")
	if _, err := r.DeferChallenge(c.ID, "explicit", "只在收到命令后恢复"); err != nil {
		t.Fatal(err)
	}
	if err := r.maintain(); err != nil {
		t.Fatal(err)
	}
	control, err := r.control(c.ID)
	if err != nil || !control.Paused || control.Reason != ReasonDeferredExplicit || !strings.Contains(control.Detail, "显式恢复") {
		t.Fatalf("explicit deferred control=%+v err=%v", control, err)
	}
}
