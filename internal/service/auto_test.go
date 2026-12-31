package service

import (
	"context"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/autonomy"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

type serviceProvider struct{}

func (serviceProvider) Capabilities() autonomy.Capabilities {
	return autonomy.Capabilities{MultipleFlags: true, Hints: true, Environments: true, Scoring: true}
}

func (serviceProvider) Snapshot(context.Context) (autonomy.RunSnapshot, error) {
	return autonomy.RunSnapshot{
		Provider: "fixture", TotalFlags: 3, TotalScore: 300,
		Challenges: []autonomy.ChallengeSnapshot{
			{ExternalID: "one", Name: "one", Description: "Multi flag", TotalScore: 200,
				FlagCount: 2, Difficulty: "medium"},
			{ExternalID: "two", Name: "two", Description: "Static", TotalScore: 100,
				FlagCount: 1, Difficulty: "easy"},
		},
	}, nil
}

func (serviceProvider) StartEnvironment(context.Context, string) (autonomy.EnvironmentResult, error) {
	return autonomy.EnvironmentResult{State: "ready", Addresses: []string{"127.0.0.1:8080"}}, nil
}

func (serviceProvider) CloseEnvironment(context.Context, string) error { return nil }

func (serviceProvider) RedeemHint(context.Context, string) (autonomy.HintResult, error) {
	return autonomy.HintResult{Text: "fixture hint"}, nil
}

func (serviceProvider) SubmitFlag(context.Context, string, string) (autonomy.SubmissionResult, error) {
	return autonomy.SubmissionResult{Correct: true, Complete: true, CorrectFlagCount: 1, TotalFlagCount: 1}, nil
}

func TestAutomaticProjectRoutesToAutonomyRuntime(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	db, err := project.Create(root, "evaluation", "auto")
	if err != nil {
		t.Fatal(err)
	}
	r, err := autonomy.Open(t.Context(), db.Dir, cfg, serviceProvider{}, autonomy.Options{
		ProviderName: "fixture", PollInterval: 20 * time.Millisecond,
		Runner: autonomy.RunnerFunc(func(context.Context, autonomy.TurnRequest) (string, error) {
			return "main turn complete", nil
		}),
	})
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err = r.Start(); err != nil {
		_ = r.Close()
		_ = db.Close()
		t.Fatal(err)
	}
	h := &host{
		ctx: t.Context(), root: root,
		projects: map[string]*resident{
			db.Info.ID: {info: db.Info, base: db, auto: r},
		},
	}
	defer h.close()

	deadline := time.Now().Add(5 * time.Second)
	for {
		var status Status
		if err = h.handleValue(Request{Action: "status"}, &status); err != nil {
			t.Fatal(err)
		}
		if len(status.Projects) == 1 && status.Projects[0].Auto != nil &&
			status.Projects[0].Auto.ChallengeCount == 2 {
			if status.Projects[0].State() != "运行中" {
				t.Fatalf("state = %q", status.Projects[0].State())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("autonomy snapshot was not reflected: %+v", status)
		}
		time.Sleep(10 * time.Millisecond)
	}

	var opened Opened
	if err = h.handleValue(Request{Action: "open", Project: db.Info.Name}, &opened); err != nil {
		t.Fatal(err)
	}
	if opened.ID != db.Info.ID || len(opened.Status) == 0 {
		t.Fatalf("unexpected opened state: %+v", opened)
	}
	if _, err = h.handle(Request{Project: db.Info.ID, Action: "command",
		Command: Command{Op: "message", Message: "prioritize the medium challenge"}}); err != nil {
		t.Fatal(err)
	}
	var snapshot map[string]any
	if err = h.handleValue(Request{Action: "snapshot", Project: db.Info.ID}, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot["auto"] == nil || snapshot["challenges"] == nil {
		t.Fatalf("missing autonomy snapshot: %+v", snapshot)
	}
	if _, err = h.handle(Request{Project: db.Info.ID, Action: "toggle"}); err == nil {
		t.Fatal("legacy schedule toggle was accepted by the autonomy runtime")
	}
	if _, err = h.handle(Request{Project: db.Info.ID, Action: "auto-policy"}); err == nil {
		t.Fatal("legacy auto policy was accepted by the autonomy runtime")
	}
}

func TestAutomaticStatusAPIWorksWithoutProviderConfiguration(t *testing.T) {
	t.Setenv(benchmarkBaseEnv, "")
	t.Setenv(benchmarkTokenEnv, "")
	root := t.TempDir()
	db, err := project.Create(root, "missing-provider", "auto")
	if err != nil {
		t.Fatal(err)
	}
	projectID := db.Info.ID
	_ = db.Close()
	h, err := newHost(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	var snapshot map[string]any
	if err = h.handleValue(Request{Action: "snapshot", Project: projectID}, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot["phase"] != "unavailable" || snapshot["error"] == nil {
		t.Fatalf("unavailable snapshot = %+v", snapshot)
	}
	var opened Opened
	if err = h.handleValue(Request{Action: "open", Project: "missing-provider"}, &opened); err != nil {
		t.Fatal(err)
	}
	if len(opened.Status) == 0 {
		t.Fatal("missing unavailable status")
	}
	if err = h.remove(projectID); err != nil {
		t.Fatalf("could not delete unavailable automatic project: %v", err)
	}
}
