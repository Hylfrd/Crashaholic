package runtime

import (
	"context"
	"testing"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestAutoSubmissionProgressControlsMultiFlagCompletion(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(root, "auto-progress", "auto")
	if err != nil {
		t.Fatal(err)
	}
	challenge, _, err := p.Import(project.Input{Name: "multi", Source: "fixture", Description: "two flags"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := p.NewSession(challenge.ID, "", "solver")
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { runtime.Close(); _ = p.Close() }()

	first, _, err := p.ReportFlag(session.ID, "flag{one}")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.SetFlagStatus(first.ID, "ACCEPTED", "accepted"); err != nil {
		t.Fatal(err)
	}
	if err = runtime.applyAutoSubmissionProgress(first, "ACCEPTED", map[string]any{
		"flag_count": float64(2), "correct_flag_count": float64(1), "is_completed": false,
	}); err != nil {
		t.Fatal(err)
	}
	if complete, err := runtime.autoComplete(challenge.ID); err != nil || complete {
		t.Fatalf("partial flag complete = %v, %v", complete, err)
	}
	control, err := runtime.control(challenge.ID)
	if err != nil || control.Reason == "complete" {
		t.Fatalf("partial control = %+v, %v", control, err)
	}

	second, _, err := p.ReportFlag(session.ID, "flag{two}")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.SetFlagStatus(second.ID, "ACCEPTED", "accepted"); err != nil {
		t.Fatal(err)
	}
	if err = runtime.applyAutoSubmissionProgress(second, "ACCEPTED", map[string]any{
		"flag_count": float64(2), "correct_flag_count": float64(2), "is_completed": true,
	}); err != nil {
		t.Fatal(err)
	}
	control, err = runtime.control(challenge.ID)
	if err != nil || control.Reason != "complete" || control.Verdict != "ACCEPTED" {
		t.Fatalf("final control = %+v, %v", control, err)
	}
}

func TestAutoHintDecisionToolsRecordAndEnforceLimit(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(root, "hint", "auto")
	if err != nil {
		t.Fatal(err)
	}
	challenge, _, err := p.Import(project.Input{Name: "hint", Source: "fixture", Description: "hint"})
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { runtime.Close(); _ = p.Close() }()

	if _, err = runtime.setAutoHintLimit(args{"challenge_id": challenge.ID, "limit": "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.recordAutoHint(args{
		"challenge_id": challenge.ID, "reason": "resolve the remaining format ambiguity", "result": "use base32",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.recordAutoHint(args{
		"challenge_id": challenge.ID, "reason": "duplicate", "result": "blocked",
	}); err == nil {
		t.Fatal("hint limit was not enforced")
	}
	status, err := runtime.autoHintStatus(args{"challenge_id": challenge.ID})
	if err != nil {
		t.Fatal(err)
	}
	if status.(map[string]any)["hint_limit"] != 1 || status.(map[string]any)["hints_used"] != 1 {
		t.Fatalf("hint status = %+v", status)
	}
}
