package runtime

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCommandCheckpointToolsAndNoEnvironmentAutoCheckpoint(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	c := importCollabChallenge(t, r, "checkpoint challenge", "")
	unpauseHeld(t, r)
	triage := triageFor(t, r, c.ID)
	if _, err := r.RequestEnvironment(triage.ID, "need target", "local poc done", "tcp"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ProvideEnvironment(c.ID, "host:31337"); err != nil {
		t.Fatal(err)
	}
	latest, err := r.P.LatestCommandCheckpoint(c.ID)
	if err == nil || latest.ID != "" {
		t.Fatalf("environment unexpectedly created checkpoint: %+v err=%v", latest, err)
	}
	command, err := r.P.NewSession(c.ID, triage.ID, "command")
	if err != nil {
		t.Fatal(err)
	}
	tools := r.checkpointTools(command)
	save := tools[0]
	result, err := save.Call(t.Context(), json.RawMessage(`{"content":"progress: local PoC ready"}`), nil)
	if err != nil || result.IsError {
		t.Fatalf("save result=%+v err=%v", result, err)
	}
	if !strings.Contains(result.Flatten(), "checkpoint_id") {
		t.Fatalf("save result=%s", result.Flatten())
	}
	read := tools[1]
	got, err := read.Call(t.Context(), json.RawMessage(`{}`), nil)
	if err != nil || got.IsError || !strings.Contains(got.Flatten(), "local PoC ready") {
		t.Fatalf("read=%s err=%v", got.Flatten(), err)
	}
}
