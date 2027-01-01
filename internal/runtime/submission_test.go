package runtime

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

func TestSubmissionVerdictNeverGuessesUnboundFields(t *testing.T) {
	data := map[string]any{"correct": true, "accepted": true, "status": "accepted"}
	if status, _ := (submissionBinding{}).interpret(data, false); status != "UNKNOWN" {
		t.Fatalf("unbound verdict was guessed as %s", status)
	}
	binding := submissionBinding{
		VerdictPath: "/nested/correct", AcceptedValues: []string{"true"}, RejectedValues: []string{"false"},
	}
	explicit := map[string]any{"nested": map[string]any{"correct": true}}
	if status, evidence := binding.interpret(explicit, false); status != "ACCEPTED" || evidence != "/nested/correct=true" {
		t.Fatalf("explicit verdict=%s evidence=%q", status, evidence)
	}
	if status, _ := binding.interpret(map[string]any{"correct": true}, false); status != "UNKNOWN" {
		t.Fatalf("wrong mapped path was accepted: %s", status)
	}
}

func TestSubmissionSessionPoolDeduplicatesConcurrentOpen(t *testing.T) {
	pool := newSubmissionSessionPool(time.Minute, 2)
	var opens atomic.Int32
	started := make(chan struct{})
	gate := make(chan struct{})
	open := func() (platformSession, contest.Discovery, error) {
		if opens.Add(1) == 1 {
			close(started)
		}
		<-gate
		return mcpPlatformSession{Client: &contest.Client{}}, contest.Discovery{}, nil
	}
	type result struct {
		entry *submissionSession
		lease *submissionSessionLease
		err   error
	}
	first := make(chan result, 1)
	go func() {
		entry, lease, err := pool.acquire(context.Background(), "fixture", open)
		first <- result{entry, lease, err}
	}()
	<-started
	second := make(chan result, 1)
	go func() {
		entry, lease, err := pool.acquire(context.Background(), "fixture", open)
		second <- result{entry, lease, err}
	}()
	// Let the second caller observe the in-flight loading entry.
	time.Sleep(10 * time.Millisecond)
	close(gate)
	a, b := <-first, <-second
	if a.err != nil || b.err != nil {
		t.Fatalf("acquire errors: %v / %v", a.err, b.err)
	}
	if opens.Load() != 1 || a.entry != b.entry || a.entry.inUse != 2 {
		t.Fatalf("opens=%d same=%v inUse=%d", opens.Load(), a.entry == b.entry, a.entry.inUse)
	}
	a.lease.release(false)
	b.lease.release(false)
	// A discarded (failed transport) session must not be handed out again.
	c, cLease, err := pool.acquire(context.Background(), "fixture", func() (platformSession, contest.Discovery, error) {
		return mcpPlatformSession{Client: &contest.Client{}}, contest.Discovery{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cLease.release(true)
	d, dLease, err := pool.acquire(context.Background(), "fixture", open)
	if err != nil {
		t.Fatal(err)
	}
	if d == c {
		t.Fatal("discarded session was reused")
	}
	dLease.release(true)
}

func TestSubmitFlagOnlyAvailableWithSelectedProjectMCP(t *testing.T) {
	r := retryFixture(t, nil)
	_, triage := helperTestChallenge(t, r)
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	exposed := func(s project.Session) bool {
		for _, available := range r.tools(s) {
			if available.Name() == "submit_flag" {
				return true
			}
		}
		return false
	}
	if exposed(main) || exposed(triage) {
		t.Fatal("submit_flag exposed without a selected project MCP")
	}
	if _, err := r.P.DB.Exec("UPDATE options SET server='fixture' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if !exposed(main) || !exposed(triage) {
		t.Fatal("submit_flag hidden after a project MCP was selected")
	}
	if _, err := r.P.DB.Exec(`INSERT INTO submission_bindings
 (server,method,flag_path,challenge_path,constants,verdict_path,accepted_values,rejected_values,updated_ms)
 VALUES('fixture','contest_submit','/flag','/challenge','{}','','[]','[]',1)`); err != nil {
		t.Fatal(err)
	}
	if !exposed(main) || !exposed(triage) {
		t.Fatal("submit_flag hidden after submission method binding")
	}
}
