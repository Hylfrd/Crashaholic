package project

import (
	"testing"
	"time"
)

func TestPauseCancelsStaleBackgroundQueueButKeepsUserInput(t *testing.T) {
	p, err := Create(t.TempDir(), "pause-queue", "auto")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	if _, err := p.DB.Exec(`CREATE TABLE turns(
 id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, message TEXT NOT NULL,
 status TEXT NOT NULL DEFAULT 'queued', result TEXT NOT NULL DEFAULT '', queued_ms INTEGER NOT NULL,
 started_ms INTEGER, finished_ms INTEGER, request_key TEXT UNIQUE, priority INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`CREATE TABLE options(id INTEGER PRIMARY KEY CHECK(id=1),paused INTEGER NOT NULL DEFAULT 0,manual_start INTEGER NOT NULL DEFAULT 0);
INSERT INTO options(id,paused,manual_start) VALUES(1,0,0)`); err != nil {
		t.Fatal(err)
	}
	c, _, err := p.Import(Input{Name: "pause-fixture", Description: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	triage, err := p.NewSession(c.ID, "", "triage")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	rows := []struct {
		key, status string
	}{
		{"user:keep", "queued"},
		{"upload:keep", "queued"},
		{"auto:env-review:stale", "queued"},
		{"auto:env-checkpoint:stale", "queued"},
		{"report:stale", "queued"},
		{"assignment:stale", "queued"},
		{"peer:stale", "queued"},
		{"system:maintain:stale", "queued"},
		{"report:running", "running"},
	}
	for _, row := range rows {
		var started any
		if row.status == "running" {
			started = now - 1000
		}
		if _, err := p.DB.Exec(`INSERT INTO turns
 (session_id,message,status,queued_ms,started_ms,request_key,priority)
 VALUES(?,?,?,?,?,?,?)`, triage.ID, "fixture "+row.key, row.status, now-2000, started, row.key, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.SetPaused(true, false); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"user:keep":                 "queued",
		"upload:keep":               "queued",
		"auto:env-review:stale":     "cancelled",
		"auto:env-checkpoint:stale": "cancelled",
		"report:stale":              "queued",
		"assignment:stale":          "queued",
		"peer:stale":                "queued",
		"system:maintain:stale":     "cancelled",
		"report:running":            "queued",
	}
	for key, status := range want {
		var got string
		if err := p.DB.QueryRow(`SELECT status FROM turns WHERE request_key=?`, key).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != status {
			t.Fatalf("%s status=%q want %q", key, got, status)
		}
	}
	// An explicit UI pause also discards never-started internal assignments
	// and reports, while durable user input remains queued.
	if err := p.SetPaused(true, true); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"report:stale", "assignment:stale", "peer:stale"} {
		var got string
		if err := p.DB.QueryRow(`SELECT status FROM turns WHERE request_key=?`, key).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != "cancelled" {
			t.Fatalf("explicit user pause left %s status=%q", key, got)
		}
	}
	for _, key := range []string{"user:keep", "upload:keep"} {
		var got string
		if err := p.DB.QueryRow(`SELECT status FROM turns WHERE request_key=?`, key).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != "queued" {
			t.Fatalf("explicit user pause changed %s to %q", key, got)
		}
	}
}
