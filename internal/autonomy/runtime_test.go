package autonomy

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/tool"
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

func findTool(tools []tool.CoreTool, name string) tool.CoreTool {
	for _, candidate := range tools {
		if candidate.Name() == name {
			return candidate
		}
	}
	return nil
}
