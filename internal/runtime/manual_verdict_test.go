package runtime

import (
	"strings"
	"testing"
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
	got, err := r.recordFlagVerdict(flag.ID, "accepted", "04 这道已经通过了，确定正确")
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
