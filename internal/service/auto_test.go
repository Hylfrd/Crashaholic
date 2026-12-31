package service

import (
	"context"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/autonomy"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

type serviceProvider struct{}

func (serviceProvider) Capabilities() autonomy.Capabilities {
	return autonomy.Capabilities{MultipleFlags: true, Hints: true, Environments: true, Scoring: true}
}

func TestAutomaticHistoryAndPreviewExposeLiveMainTurn(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	db, err := project.Create(root, "preview", "auto")
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	runtime, err := autonomy.Open(t.Context(), db.Dir, cfg, serviceProvider{}, autonomy.Options{
		ProviderName: "fixture", PollInterval: time.Hour,
		Runner: autonomy.RunnerFunc(func(ctx context.Context, req autonomy.TurnRequest) (string, error) {
			if req.Emit != nil {
				req.Emit("visible_delta", "正在核对公开状态")
			}
			if req.OnTool != nil {
				req.OnTool(agent.ToolActivity{
					CallID: "call-1", Name: "auto_status", Status: "running",
					Instruction: `{"scope":"global"}`, Result: "",
				})
			}
			entered <- struct{}{}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-release:
				return "自主决策完成", nil
			}
		}),
	})
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err = runtime.Start(); err != nil {
		_ = runtime.Close()
		_ = db.Close()
		t.Fatal(err)
	}
	h := &host{ctx: t.Context(), root: root, projects: map[string]*resident{
		db.Info.ID: {info: db.Info, base: db, auto: runtime},
	}}
	defer h.close()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("AutoMain did not start")
	}
	var rows []HistoryEntry
	if err = h.handleValue(Request{Project: db.Info.ID, Action: "history",
		Command: Command{Session: "main"}}, &rows); err != nil {
		t.Fatal(err)
	}
	foundTool := false
	for _, row := range rows {
		if row.Position == 4 && row.Text == "auto_status" && row.Instruction != "" {
			foundTool = true
		}
	}
	if !foundTool {
		t.Fatalf("history did not expose tool activity: %+v", rows)
	}
	var preview HistoryEntry
	if err = h.handleValue(Request{Project: db.Info.ID, Action: "preview",
		Command: Command{Session: "main"}}, &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Position != 3 || preview.Text != "正在核对公开状态" || preview.Detail != "auto_status" {
		t.Fatalf("preview = %+v", preview)
	}
	close(release)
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
	var settings autonomy.RuntimeSettings
	if err = h.handleValue(Request{Project: db.Info.ID, Action: "auto-settings"}, &settings); err != nil {
		t.Fatal(err)
	}
	settings.MaxEnvironments = 2
	settings.MaxSolvers = 3
	settings.DefaultCompletionRule = "all"
	settings.DefaultHintLimit = 1
	var configured autonomy.RuntimeSettings
	if err = h.handleValue(Request{Project: db.Info.ID, Action: "auto-configure-settings", AutoSettings: settings}, &configured); err != nil {
		t.Fatal(err)
	}
	if configured.MaxEnvironments != 2 || configured.MaxSolvers != 3 ||
		configured.DefaultCompletionRule != "all" || configured.DefaultHintLimit != 1 {
		t.Fatalf("configured settings = %+v", configured)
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
	var snapshot struct {
		Project project.Info    `json:"project"`
		Auto    autonomy.Status `json:"auto"`
	}
	if err = h.handleValue(Request{Action: "snapshot", Project: projectID}, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Auto.Phase != "unavailable" || snapshot.Auto.LastError == "" {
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
