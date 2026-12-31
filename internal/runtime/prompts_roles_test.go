package runtime

import (
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestPromptSeparatesTriageAndCommandDelegation(t *testing.T) {
	r := Runtime{
		P:      &project.Project{Info: project.Info{Mode: "manual"}},
		Config: settings.Config{Root: t.TempDir()},
	}
	prompt := func(role string) string {
		return r.prompt(project.Session{Role: role, SourceDir: t.TempDir()})
	}

	triage := prompt("triage")
	for _, want := range []string{`delegate_agent(role="command")`, "checkpoint_id"} {
		if !strings.Contains(triage, want) {
			t.Fatalf("Triage prompt missing %q", want)
		}
	}
	for _, unwanted := range []string{"Solver 委派规则", `delegate_agent(role="solver")`, "reassign_solver", "execution_mode 默认 parallel", "easy 且路线明确"} {
		if strings.Contains(triage, unwanted) {
			t.Fatalf("Triage prompt still contains Command rule %q", unwanted)
		}
	}

	command := prompt("command")
	for _, want := range []string{"Solver 委派规则", `delegate_agent(role="solver")`, "reassign_solver", "execution_mode 默认 parallel", "checkpoint_id"} {
		if !strings.Contains(command, want) {
			t.Fatalf("Command prompt missing %q", want)
		}
	}
	if strings.Contains(command, "交给 Command（写进 delegate_agent 的 task") {
		t.Fatal("Command prompt contains Triage handoff instructions")
	}
}
