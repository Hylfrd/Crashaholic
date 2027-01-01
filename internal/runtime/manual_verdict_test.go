package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestManualUserVerdictUpdatesFlagStatus(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	c := importCollabChallenge(t, r, "manual verdict", "")
	unpauseHeld(t, r)
	triage := triageFor(t, r, c.ID)
	flag, _, err := r.Report(triage.ID, "flag{manual-verdict}")
	if err != nil {
		t.Fatal(err)
	}
	if flag.Status != "DELIVERED" {
		t.Fatalf("initial manual flag status=%q", flag.Status)
	}
	if _, err := r.recordFlagVerdict(flag.ID, "accepted", "这个是不是已经通过了？"); err == nil {
		t.Fatal("question was accepted as a user verdict")
	}
	got, err := r.recordFlagVerdict(flag.ID, "accepted", "确认正确")
	if err != nil || got["status"] != "ACCEPTED" || got["updated"] != true {
		t.Fatalf("manual verdict=%+v err=%v", got, err)
	}
	flags, err := r.P.CurrentFlags()
	if err != nil {
		t.Fatal(err)
	}
	for _, current := range flags {
		if current.ID != flag.ID {
			continue
		}
		if current.Status != "ACCEPTED" || !strings.Contains(current.Receipt, `"source":"user"`) {
			t.Fatalf("updated flag=%+v", current)
		}
		return
	}
	t.Fatal("updated flag is not current")
}

func TestManualVerdictUsesInlineUserMessage(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	c := importCollabChallenge(t, r, "inline verdict", "")
	unpauseHeld(t, r)
	triage := triageFor(t, r, c.ID)
	flag, _, err := r.Report(triage.ID, "flag{inline-verdict}")
	if err != nil {
		t.Fatal(err)
	}
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	started, err := r.enqueuePriority(main, "先检查其它材料", "user:started", 100)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := r.P.StartTurn(main, started, time.Now().UnixMilli())
	if err != nil || !claimed {
		t.Fatalf("start main turn: claimed=%v err=%v", claimed, err)
	}
	inline, err := r.enqueuePriority(main, "确认正确", "user:inline", 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.P.DB.Exec("UPDATE turns SET status='delivered' WHERE id=?", inline); err != nil {
		t.Fatal(err)
	}
	got, err := r.recordFlagVerdict(flag.ID, "accepted", r.latestDirectUserText("先检查其它材料"))
	if err != nil || got["status"] != "ACCEPTED" || got["updated"] != true {
		t.Fatalf("inline manual verdict=%+v err=%v", got, err)
	}
}

func TestManualRejectedVerdictReturnsChallengeToCommand(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	r.Config.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	r.Config.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	c := importCollabChallenge(t, r, "manual rejection", "")
	unpauseHeld(t, r)
	triage := triageFor(t, r, c.ID)
	command, err := r.Delegate(triage.ID, "command", "solve the replacement candidate")
	if err != nil {
		t.Fatal(err)
	}
	flag, _, err := r.Report(triage.ID, "flag{wrong}")
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.recordFlagVerdict(flag.ID, "rejected", "flag错误")
	if err != nil || got["status"] != "REJECTED" || got["updated"] != true {
		t.Fatalf("manual rejection=%+v err=%v", got, err)
	}
	state, err := r.control(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if state.waiting() || !state.allows("command") || !state.allows("solver") {
		t.Fatalf("challenge remained blocked after rejection: %+v", state)
	}
	// The verdict handoff is idempotent even if a periodic delivery and the
	// rejection pulse race with each other.
	if err := r.deliverLocal(); err != nil {
		t.Fatal(err)
	}
	if err := r.deliverLocal(); err != nil {
		t.Fatal(err)
	}
	key := "return:" + flag.ID
	var count int
	if err := r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE session_id=? AND request_key=?", command.ID, key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rejection return turns=%d", count)
	}
	// Release the scheduler and verify the queued handoff really runs rather
	// than only existing as a row.
	r.mu.Lock()
	r.hold = false
	r.mu.Unlock()
	if err := r.dispatch(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var status string
		if err := r.P.DB.QueryRow("SELECT status FROM turns WHERE session_id=? AND request_key=?", command.ID, key).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status == "completed" {
			break
		}
		if time.Now().After(deadline) {
			rows, queryErr := r.P.DB.Query("SELECT id,status,coalesce(request_key,'') FROM turns WHERE session_id=? ORDER BY id", command.ID)
			if queryErr != nil {
				t.Fatal(queryErr)
			}
			defer rows.Close()
			var states []string
			for rows.Next() {
				var id int64
				var turnStatus, requestKey string
				if scanErr := rows.Scan(&id, &turnStatus, &requestKey); scanErr != nil {
					t.Fatal(scanErr)
				}
				states = append(states, requestKey+":"+turnStatus)
			}
			t.Fatalf("rejection handoff remained %q; command turns=%v", status, states)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestManualVerdictToolOnlyAvailableToDirectManualMain(t *testing.T) {
	for _, test := range []struct {
		mode, key string
		direct    bool
		want      bool
	}{
		{"manual", "user:verdict", true, true},
		{"manual", "peer:report", false, false},
		{"auto", "user:verdict", true, false},
	} {
		r, _ := openCollabRuntime(t, test.mode)
		found := false
		for _, available := range r.mainTurnTools(Options{}, test.direct, "这个已经通过了", test.key) {
			found = found || available.Name() == "record_flag_verdict"
		}
		if found != test.want {
			t.Fatalf("mode=%s direct=%v key=%s exposed=%v want=%v", test.mode, test.direct, test.key, found, test.want)
		}
	}
}

func TestAutomaticProjectRejectsUserVerdictRecording(t *testing.T) {
	r, _ := openCollabRuntime(t, "auto")
	if _, err := r.recordFlagVerdict("flag", "accepted", "已经通过了"); err == nil {
		t.Fatal("automatic project accepted a manual verdict")
	}
}

func TestManualMultiFlagAcceptanceContinuesUntilExplicitCompletion(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	c := importCollabChallenge(t, r, "manual multi flag", "")
	unpauseHeld(t, r)
	triage := triageFor(t, r, c.ID)
	first, _, err := r.Report(triage.ID, "flag{first}")
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.recordFlagVerdict(first.ID, "accepted", "第一枚确认正确")
	if err != nil || got["is_completed"] != false {
		t.Fatalf("first verdict=%+v err=%v", got, err)
	}
	state, err := r.control(c.ID)
	if err != nil || state.Verdict == "ACCEPTED" || !state.allows("command") {
		t.Fatalf("challenge stopped after one accepted flag: %+v err=%v", state, err)
	}
	second, _, err := r.Report(triage.ID, "flag{second}")
	if err != nil {
		t.Fatalf("second candidate blocked: %v", err)
	}
	got, err = r.recordFlagVerdictState(second.ID, "accepted", "两枚都通过了，整题做完了", true)
	if err != nil || got["is_completed"] != true {
		t.Fatalf("final verdict=%+v err=%v", got, err)
	}
	state, err = r.control(c.ID)
	if err != nil || state.Verdict != "ACCEPTED" || state.Reason != "complete" {
		t.Fatalf("final control=%+v err=%v", state, err)
	}
}
