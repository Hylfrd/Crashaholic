package runtime

import (
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

func TestDelegateModePersistsSolverExecutionMode(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	c := importCollabChallenge(t, r, "assignment challenge", "")
	unpauseHeld(t, r)
	triage := triageFor(t, r, c.ID)
	command, err := r.P.NewSession(c.ID, triage.ID, "command")
	if err != nil {
		t.Fatal(err)
	}
	solver, err := r.DelegateMode(command.ID, "solver", "方向：only writer\n独占执行", "exclusive")
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.P.SolverAssignmentBySession(solver.ID)
	if err != nil || a.Mode != "exclusive" || a.ParentSessionID != command.ID {
		t.Fatalf("assignment=%+v err=%v", a, err)
	}
	owner, err := r.P.ActiveExclusiveAssignment(c.ID)
	if err != nil || owner != solver.ID {
		t.Fatalf("owner=%q want %q err=%v", owner, solver.ID, err)
	}
	if _, _, err := r.P.SetEnvironmentSlot(c.ID, "primary", "ready", "tcp", "host:1337", "", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.P.SaveCommandCheckpoint(command.ID, "facts and next steps"); err != nil {
		t.Fatal(err)
	}
	status, err := r.Status()
	if err != nil {
		t.Fatal(err)
	}
	items := status["challenges"].([]map[string]any)
	if len(items) != 1 {
		t.Fatalf("challenges=%+v", items)
	}
	slot, ok := items[0]["environment_slot"].(project.EnvironmentSlot)
	if !ok || slot.Revision != 1 || slot.State != "ready" {
		t.Fatalf("environment slot=%#v", items[0]["environment_slot"])
	}
	checkpoint, ok := items[0]["checkpoint"].(project.CommandCheckpointSummary)
	if !ok || checkpoint.Count != 1 || checkpoint.CommandSessionID != command.ID {
		t.Fatalf("checkpoint=%#v", items[0]["checkpoint"])
	}
	displayed := false
	for _, state := range items[0]["sessions"].([]SessionState) {
		if state.ID == solver.ID {
			displayed = state.ExecutionMode == "exclusive"
		}
	}
	if !displayed {
		t.Fatalf("solver assignment missing from status: %+v", items[0]["sessions"])
	}
}
