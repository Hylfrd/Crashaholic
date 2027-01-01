package manual

import (
	"testing"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

func toolNames(items []tool.CoreTool) map[string]bool {
	out := map[string]bool{}
	for _, item := range items {
		out[item.Name()] = true
	}
	return out
}

func TestManualToolsBelongToManualApplication(t *testing.T) {
	r := &Runtime{}

	main := toolNames(r.MainTools(nil, project.Session{Role: "main"}))
	if !main["list_human_requests"] {
		t.Fatalf("MainTools = %v, missing list_human_requests", main)
	}

	role := toolNames(r.RoleTools(nil, project.Session{Role: "solver"}))
	if !role["request_user_help"] {
		t.Fatalf("RoleTools = %v, missing request_user_help", role)
	}
	if got := r.RoleTools(nil, project.Session{Role: "writeup"}); len(got) != 0 {
		t.Fatalf("writeup unexpectedly received Manual help tools: %v", toolNames(got))
	}

	edits := toolNames(r.MainEdits(nil, project.Session{Role: "main"}, "", "确认正确", "user:test"))
	for _, name := range []string{"record_flag_verdict", "answer_user_help", "dismiss_user_help", "provide_environment"} {
		if !edits[name] {
			t.Fatalf("MainEdits = %v, missing %s", edits, name)
		}
	}
}
