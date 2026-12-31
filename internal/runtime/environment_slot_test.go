package runtime

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

func TestReadEnvironmentSlotToolReturnsCurrentMutableResource(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	c := importCollabChallenge(t, r, "slot challenge", "")
	triage := triageFor(t, r, c.ID)
	if _, _, err := r.P.SetEnvironmentSlot(c.ID, "primary", "ready", "tcp",
		`{"details":"host:31337"}`, "", "main"); err != nil {
		t.Fatal(err)
	}
	result, err := r.readEnvironmentSlotTool(triage).Call(t.Context(), json.RawMessage(`{}`), nil)
	if err != nil || result.IsError {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	text := result.Flatten()
	for _, want := range []string{`"slot":"primary"`, `"revision":1`, `"state":"ready"`, `"details":"host:31337"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("result %q missing %q", text, want)
		}
	}
}

func TestImportEnvironmentUpdatesSlotNotSourceVersion(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	c, _, err := r.Import(project.Input{
		Name: "environment import", Source: "manual", Description: "same material",
		Environment: json.RawMessage(`{"details":"host-a:1"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := r.P.EnvironmentSlot(c.ID, "primary")
	if err != nil || first.Revision != 1 || !strings.Contains(first.Connection, "host-a:1") {
		t.Fatalf("first slot=%+v err=%v", first, err)
	}
	in, err := r.P.Input(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	in.Environment = json.RawMessage(`{"details":"host-b:2"}`)
	updated, changed, err := r.Import(in)
	if err != nil {
		t.Fatal(err)
	}
	if changed || updated.Version != c.Version {
		t.Fatalf("environment update changed source: changed=%v version=%d old=%d", changed, updated.Version, c.Version)
	}
	second, err := r.P.EnvironmentSlot(c.ID, "primary")
	if err != nil || second.Revision != 2 || !strings.Contains(second.Connection, "host-b:2") {
		t.Fatalf("second slot=%+v err=%v", second, err)
	}
}
