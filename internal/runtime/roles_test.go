package runtime

import (
	"strings"
	"testing"

	"github.com/Autumn-27/artex/internal/project"
)

// Check the tools actually passed to RunLocal, including the separation
// between the project inbox and challenge workspaces.
func TestProjectRoleBoundaries(t *testing.T) {
	for _, mode := range []string{"manual", "auto"} {
		r := Runtime{P: &project.Project{Info: project.Info{Mode: mode}}}
		for _, role := range []string{"main", "triage", "command", "solver", "writeup"} {
			t.Run(mode+"/"+role, func(t *testing.T) {
				s := project.Session{Role: role}
				prompt := r.prompt(s)
				have := make(map[string]bool)
				for _, tool := range r.tools(s) {
					have[tool.Name()] = true
				}
				for name, allowed := range map[string]bool{
					"main_inbox":        role == "main",
					"receive_challenge": role == "main" && mode == "manual",
					"discover_contest":  role == "main" && mode == "auto",
					"delegate_agent":    role == "triage" || role == "command",
					"report_flag":       role == "solver",
					"publish_writeup":   role == "writeup",
					"write_file":        role != "main",
				} {
					if have[name] != allowed {
						t.Errorf("tool %s available=%v, want %v", name, have[name], allowed)
					}
					if !allowed && strings.Contains(prompt, name) {
						t.Errorf("role prompt advertises unavailable tool %s", name)
					}
				}
			})
		}
	}
}
