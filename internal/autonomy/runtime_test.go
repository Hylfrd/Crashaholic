package autonomy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

type fakeProvider struct {
	mu sync.Mutex

	challenges []ChallengeSnapshot
	started    int
	closed     int
	hints      int
	startFails int
	submit     func(challengeID, value string) SubmissionResult
}

func (f *fakeProvider) Capabilities() Capabilities {
	return Capabilities{MultipleFlags: true, Hints: true, Environments: true, Scoring: true}
}

func (f *fakeProvider) Snapshot(context.Context) (RunSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return RunSnapshot{
		Provider: "fake", ObservedAt: time.Now(),
		Challenges: append([]ChallengeSnapshot(nil), f.challenges...),
	}, nil
}

func (f *fakeProvider) StartEnvironment(_ context.Context, id string) (EnvironmentResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started++
	if f.startFails > 0 {
		f.startFails--
		return EnvironmentResult{}, &PlatformError{Status: 503, Code: "resource_unavailable", Message: "busy", Retryable: true}
	}
	return EnvironmentResult{ChallengeID: id, Addresses: []string{"127.0.0.1:9000"}, State: "ready"}, nil
}

func (f *fakeProvider) CloseEnvironment(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
	return nil
}

func (f *fakeProvider) RedeemHint(_ context.Context, id string) (HintResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hints++
	return HintResult{ChallengeID: id, Text: "inspect the input boundary"}, nil
}

func (f *fakeProvider) SubmitFlag(_ context.Context, id, value string) (SubmissionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submit == nil {
		return SubmissionResult{}, errors.New("submit callback missing")
	}
	return f.submit(id, value), nil
}

func openFakeRuntime(t *testing.T, provider Provider, runner TurnRunner, opts Options) *Runtime {
	t.Helper()
	if opts.ProviderName == "" {
		opts.ProviderName = "fake"
	}
	if opts.Runner == nil {
		opts.Runner = runner
	}
	opts.PollInterval = time.Hour
	runtime, err := Open(t.Context(), t.TempDir(), settings.Config{}, provider, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	return runtime
}

func TestMultipleFlagsRemainActiveUntilProviderCompletion(t *testing.T) {
	provider := &fakeProvider{challenges: []ChallengeSnapshot{{
		ExternalID: "multi", Name: "multi", Description: "two flags",
		FlagCount: 2, CorrectFlagCount: 0, IsCompleted: false,
		ContainerStatus: "stopped",
	}}}
	provider.submit = func(challengeID, value string) SubmissionResult {
		if value == "first" {
			return SubmissionResult{ChallengeID: challengeID, Correct: true, Complete: false,
				CorrectFlagCount: 1, TotalFlagCount: 2, CumulativeScore: 50}
		}
		return SubmissionResult{ChallengeID: challengeID, Correct: true, Complete: true,
			CorrectFlagCount: 2, TotalFlagCount: 2, CumulativeScore: 100}
	}
	runtime := openFakeRuntime(t, provider, nil, Options{MaxEnvironments: 1})
	if err := runtime.store.initRun("fake", time.Time{}, "running"); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, err := runtime.ReportCandidate("multi", "first", "first proof")
	if err != nil {
		t.Fatal(err)
	}
	first, err = runtime.SubmitCandidate(t.Context(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Correct || first.Complete {
		t.Fatalf("first result = %+v", first)
	}
	challenge, err := runtime.store.challenge("multi")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.effectiveComplete(challenge) {
		t.Fatal("partial multi-flag progress completed the challenge")
	}
	if _, err = runtime.StartEnvironment(t.Context(), "multi"); err != nil {
		t.Fatalf("partial challenge could not use its environment: %v", err)
	}
	second, err := runtime.ReportCandidate("multi", "second", "second proof")
	if err != nil {
		t.Fatal(err)
	}
	second, err = runtime.SubmitCandidate(t.Context(), second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Correct || !second.Complete {
		t.Fatalf("second result = %+v", second)
	}
	challenge, err = runtime.store.challenge("multi")
	if err != nil {
		t.Fatal(err)
	}
	if !runtime.effectiveComplete(challenge) {
		t.Fatalf("completed multi-flag challenge was still active: %+v; submission=%+v", challenge, second)
	}
	status, err := runtime.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.CorrectFlags != 2 || status.TotalFlags != 2 || status.CompletedChallenges != 1 {
		t.Fatalf("status = %+v", status)
	}
	if err = runtime.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestAutonomousMainCanAllocateHintWithinPolicy(t *testing.T) {
	provider := &fakeProvider{challenges: []ChallengeSnapshot{{
		ExternalID: "hard", Name: "hard", FlagCount: 1, ContainerStatus: "stopped",
	}}}
	runtime := openFakeRuntime(t, provider, nil, Options{})
	if _, err := runtime.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.SetFlagPolicy("hard", "provider", 1); err != nil {
		t.Fatal(err)
	}
	hint, err := runtime.RedeemHint(t.Context(), "hard", "time is short and the leading family is uncertain")
	if err != nil || hint.Text == "" {
		t.Fatalf("first hint = %+v, %v", hint, err)
	}
	if _, err = runtime.RedeemHint(t.Context(), "hard", "ask again"); err == nil {
		t.Fatal("second hint bypassed the configured per-challenge limit")
	}
	if provider.hints != 1 {
		t.Fatalf("provider hints = %d, want 1", provider.hints)
	}
	if err = runtime.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEnvironmentStartRetriesTransientProviderFailures(t *testing.T) {
	provider := &fakeProvider{
		startFails: 2,
		challenges: []ChallengeSnapshot{{ExternalID: "web", Name: "web", FlagCount: 1}},
	}
	runtime := openFakeRuntime(t, provider, nil, Options{MaxEnvironments: 1})
	if _, err := runtime.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	env, err := runtime.StartEnvironment(t.Context(), "web")
	if err != nil {
		t.Fatal(err)
	}
	if env.State != "ready" || provider.started != 3 {
		t.Fatalf("environment = %+v, attempts = %d", env, provider.started)
	}
}

func TestRuntimeDefaultsAndProjectConfiguration(t *testing.T) {
	provider := &fakeProvider{challenges: []ChallengeSnapshot{
		{ExternalID: "one", Name: "one", FlagCount: 2},
		{ExternalID: "two", Name: "two", FlagCount: 1},
	}}
	runtime := openFakeRuntime(t, provider, nil, Options{
		MaxEnvironments: 2, MaxSolvers: 3,
		DefaultCompletionRule: "all", DefaultHintLimit: 2,
	})
	if _, err := runtime.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	one, err := runtime.store.challenge("one")
	if err != nil {
		t.Fatal(err)
	}
	if one.CompletionRule != "all" || one.HintLimit != 2 {
		t.Fatalf("default policy not applied: %+v", one)
	}
	configured, err := runtime.Configure(RuntimeSettings{
		DeadlineMS: time.Now().Add(time.Hour).UnixMilli(), MaxEnvironments: 3, MaxSolvers: 5,
		DefaultCompletionRule: "provider", DefaultHintLimit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if configured.MaxEnvironments != 3 || configured.MaxSolvers != 5 ||
		configured.DefaultCompletionRule != "provider" || configured.DefaultHintLimit != 1 {
		t.Fatalf("configured = %+v", configured)
	}
	two, err := runtime.store.challenge("two")
	if err != nil {
		t.Fatal(err)
	}
	if two.CompletionRule != "provider" || two.HintLimit != 1 {
		t.Fatalf("challenge policy was not updated: %+v", two)
	}
	status, err := runtime.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.MaxEnvironments != 3 || status.MaxSolvers != 5 || status.DefaultHintLimit != 1 {
		t.Fatalf("status limits = %+v", status)
	}
}

func TestAutonomousMainAndSolverCompleteLoop(t *testing.T) {
	provider := &fakeProvider{challenges: []ChallengeSnapshot{{
		ExternalID: "web-one", Name: "web-one", Description: "find the flag",
		FlagCount: 1, CorrectFlagCount: 0, IsCompleted: false, ContainerStatus: "stopped",
	}}}
	provider.submit = func(challengeID, value string) SubmissionResult {
		return SubmissionResult{ChallengeID: challengeID, Correct: value == "flag{ok}", Complete: true,
			CorrectFlagCount: 1, TotalFlagCount: 1, CumulativeScore: 100}
	}
	var mainCalls atomic.Int32
	runnerDone := make(chan struct{})
	var runtime *Runtime
	runner := RunnerFunc(func(ctx context.Context, req TurnRequest) (string, error) {
		if req.Role == "solver" {
			report := findTool(req.Tools, "report_flag")
			if report == nil {
				return "", errors.New("solver did not receive report_flag")
			}
			result, err := report.Call(ctx, json.RawMessage(`{"value":"flag{ok}","evidence":"HTTP response contained it"}`), &tool.ToolContext{})
			if err != nil {
				return "", err
			}
			if result.IsError {
				return "", errors.New(result.Flatten())
			}
			return "candidate reported", nil
		}
		call := mainCalls.Add(1)
		switch call {
		case 1:
			delegate := findTool(req.Tools, "delegate_solver")
			if delegate == nil {
				return "", errors.New("main did not receive delegate_solver")
			}
			result, err := delegate.Call(ctx, json.RawMessage(`{"challenge_id":"web-one","task":"solve the web task and report the candidate"}`), &tool.ToolContext{})
			if err != nil {
				return "", err
			}
			if result.IsError {
				return "", errors.New(result.Flatten())
			}
			return "solver delegated", nil
		case 2:
			pending, err := runtime.store.pendingSubmissions()
			if err != nil || len(pending) != 1 {
				return "", errors.New("candidate from solver was not persisted")
			}
			submit := findTool(req.Tools, "submit_flag")
			input, _ := json.Marshal(map[string]any{"submission_id": pending[0].ID})
			result, err := submit.Call(ctx, input, &tool.ToolContext{})
			if err != nil {
				return "", err
			}
			if result.IsError {
				return "", errors.New(result.Flatten())
			}
			return "candidate submitted", nil
		default:
			select {
			case <-runnerDone:
			default:
				close(runnerDone)
			}
			return "no further work", nil
		}
	})
	runtime = openFakeRuntime(t, provider, runner, Options{MaxSolvers: 1})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, err := runtime.Status()
		if err == nil && status.Phase == "completed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	status, err := runtime.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.Phase != "completed" || status.CorrectFlags != 1 || status.CompletedChallenges != 1 {
		t.Fatalf("run status = %+v, main calls = %d", status, mainCalls.Load())
	}
	sessions, err := runtime.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Role != "solver" || sessions[0].Status != "completed" {
		t.Fatalf("sessions = %+v", sessions)
	}
	if err = runtime.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMainHistoryTracksInputPreviewToolsAndReply(t *testing.T) {
	provider := &fakeProvider{}
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	runner := RunnerFunc(func(ctx context.Context, req TurnRequest) (string, error) {
		call := calls.Add(1)
		if call == 1 {
			req.Emit("visible_delta", "inspecting the target")
			req.OnTool(agent.ToolActivity{
				CallID: "call-1", Name: "bash", Status: "running",
				Instruction: `curl http://target`,
			})
			close(started)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-release:
			}
			req.OnTool(agent.ToolActivity{
				CallID: "call-1", Name: "bash", Status: "completed",
				Instruction: `curl http://target`, Result: "HTTP 200",
			})
			return "first response", nil
		}
		return "operator directive queued", nil
	})
	runtime := openFakeRuntime(t, provider, runner, Options{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("Main did not enter its first turn")
	}
	mainID := runtime.mainID()
	preview, err := runtime.Preview(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if preview.ID == 0 || preview.Tool != "bash" || !strings.Contains(preview.Text, "inspecting") {
		t.Fatalf("running preview = %+v", preview)
	}
	history, err := runtime.History(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Status != "running" ||
		history[0].Source != "system" || len(history[0].Activities) != 1 ||
		history[0].Activities[0].Status != "running" {
		t.Fatalf("running history = %+v", history)
	}
	close(release)
	waitForAutonomy(t, func() bool {
		rows, err := runtime.History(mainID)
		return err == nil && len(rows) == 1 && rows[0].Status == "completed"
	})
	history, err = runtime.History(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if history[0].Result != "first response" || len(history[0].Activities) != 1 ||
		history[0].Activities[0].Status != "completed" ||
		history[0].Activities[0].Result != "HTTP 200" {
		t.Fatalf("completed history = %+v", history[0])
	}
	if err = runtime.SendMainMessage("prioritize the medium challenge"); err != nil {
		t.Fatal(err)
	}
	waitForAutonomy(t, func() bool {
		rows, err := runtime.History(mainID)
		return err == nil && len(rows) == 2 && rows[1].Status == "completed"
	})
	history, err = runtime.History(mainID)
	if err != nil {
		t.Fatal(err)
	}
	if history[1].Source != "user" || history[1].Message != "prioritize the medium challenge" {
		t.Fatalf("operator turn = %+v", history[1])
	}
	sessions, err := runtime.ViewSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Role != "main" || sessions[0].ID != mainID {
		t.Fatalf("view sessions = %+v", sessions)
	}
}

func TestSolverHistoryUsesIndependentSessionAndPreview(t *testing.T) {
	provider := &fakeProvider{challenges: []ChallengeSnapshot{{
		ExternalID: "web", Name: "web", Description: "inspect me", FlagCount: 1,
	}}}
	solverStarted := make(chan string, 1)
	release := make(chan struct{})
	runner := RunnerFunc(func(ctx context.Context, req TurnRequest) (string, error) {
		if req.Role != "solver" {
			return "main turn complete", nil
		}
		req.Emit("visible_delta", "checking headers")
		req.OnTool(agent.ToolActivity{
			CallID: "solver-tool", Name: "read_file", Status: "running",
			Instruction: `{"path":"notes.txt"}`,
		})
		solverStarted <- req.ID
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
		}
		req.OnTool(agent.ToolActivity{
			CallID: "solver-tool", Name: "read_file", Status: "completed",
			Instruction: `{"path":"notes.txt"}`, Result: "header found",
		})
		return "solver report", nil
	})
	runtime := openFakeRuntime(t, provider, runner, Options{MaxSolvers: 1})
	if _, err := runtime.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	session, err := runtime.DelegateSolver(t.Context(), "web", "inspect response headers")
	if err != nil {
		t.Fatal(err)
	}
	var solverID string
	select {
	case solverID = <-solverStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("Solver did not start")
	}
	if solverID != session.ID {
		t.Fatalf("solver ID = %q, queued session = %q", solverID, session.ID)
	}
	preview, err := runtime.Preview(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if preview.ID == 0 || preview.Tool != "read_file" || !strings.Contains(preview.Text, "checking headers") {
		t.Fatalf("solver preview = %+v", preview)
	}
	rows, err := runtime.History(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != "running" || rows[0].Role != "solver" ||
		rows[0].ChallengeID != "web" || len(rows[0].Activities) != 1 {
		t.Fatalf("solver running history = %+v", rows)
	}
	close(release)
	waitForAutonomy(t, func() bool {
		rows, err := runtime.History(session.ID)
		return err == nil && len(rows) == 1 && rows[0].Status == "completed"
	})
	rows, err = runtime.History(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].Result != "solver report" || rows[0].Activities[0].Result != "header found" {
		t.Fatalf("solver completed history = %+v", rows[0])
	}
	sessions, err := runtime.ViewSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[0].Role != "main" || sessions[1].ID != session.ID ||
		sessions[1].Role != "solver" || sessions[1].Status != "completed" {
		t.Fatalf("view sessions = %+v", sessions)
	}
}

func TestQueuedAndFailedTurnsRemainInspectable(t *testing.T) {
	provider := &fakeProvider{}
	runner := RunnerFunc(func(context.Context, TurnRequest) (string, error) {
		return "", errors.New("model backend unavailable")
	})
	runtime := openFakeRuntime(t, provider, runner, Options{})
	turn, err := runtime.queueMainMessage("inspect the run", "system")
	if err != nil {
		t.Fatal(err)
	}
	queued, err := runtime.History(runtime.mainID())
	if err != nil {
		t.Fatal(err)
	}
	if len(queued) != 1 || queued[0].Status != "queued" || queued[0].ID != turn.ID {
		t.Fatalf("queued history = %+v", queued)
	}
	if err = runtime.runMainTurn(turn.ID, turn.Message); err == nil {
		t.Fatal("failing runner was reported as successful")
	}
	failed, err := runtime.History(runtime.mainID())
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || failed[0].Status != "failed" ||
		!strings.Contains(failed[0].Error, "model backend unavailable") {
		t.Fatalf("failed history = %+v", failed)
	}
}

func waitForAutonomy(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for autonomous state")
}

func findTool(tools []tool.CoreTool, name string) tool.CoreTool {
	for _, candidate := range tools {
		if candidate.Name() == name {
			return candidate
		}
	}
	return nil
}
