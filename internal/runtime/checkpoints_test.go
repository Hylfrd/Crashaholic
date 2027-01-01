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

func checkpointToolResult(t *testing.T, result interface {
	Flatten() string
}, err error) map[string]any {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(result.Flatten()), &out); err != nil {
		t.Fatalf("decode tool result %q: %v", result.Flatten(), err)
	}
	return out
}

func TestCommandCheckpointEditDeleteAndPagination(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	c := importCollabChallenge(t, r, "checkpoint lifecycle", "")
	unpauseHeld(t, r)
	triage := triageFor(t, r, c.ID)
	command, err := r.P.NewSession(c.ID, triage.ID, "command")
	if err != nil {
		t.Fatal(err)
	}
	tools := r.checkpointTools(command)
	if len(tools) != 5 {
		t.Fatalf("checkpoint tool count=%d", len(tools))
	}
	save, read, list, edit, del := tools[0], tools[1], tools[2], tools[3], tools[4]
	var ids []string
	for _, content := range []string{"first", "second", "third"} {
		raw, err := json.Marshal(map[string]string{"content": content})
		if err != nil {
			t.Fatal(err)
		}
		got, err := save.Call(t.Context(), raw, nil)
		out := checkpointToolResult(t, got, err)
		ids = append(ids, out["checkpoint_id"].(string))
	}

	raw, _ := json.Marshal(map[string]string{"checkpoint_id": ids[0], "content": "first edited"})
	got, err := edit.Call(t.Context(), raw, nil)
	edited := checkpointToolResult(t, got, err)
	if edited["changed"] != true || edited["revision"].(float64) != 2 {
		t.Fatalf("edit result=%v", edited)
	}
	got, err = edit.Call(t.Context(), raw, nil)
	unchanged := checkpointToolResult(t, got, err)
	if unchanged["changed"] != false {
		t.Fatalf("idempotent edit result=%v", unchanged)
	}

	got, err = read.Call(t.Context(), json.RawMessage(`{"checkpoint_id":"`+ids[0]+`"}`), nil)
	if err != nil || got.IsError || !strings.Contains(got.Flatten(), "first edited") {
		t.Fatalf("read edited=%s err=%v", got.Flatten(), err)
	}
	got, err = list.Call(t.Context(), json.RawMessage(`{"limit":1,"offset":0}`), nil)
	page := checkpointToolResult(t, got, err)
	if page["total"].(float64) != 3 || page["count"].(float64) != 1 || page["has_more"] != true || page["next_offset"].(float64) != 1 {
		t.Fatalf("first page=%v", page)
	}
	if page["checkpoints"].([]any)[0].(map[string]any)["checkpoint_id"] != ids[0] {
		t.Fatalf("edited checkpoint was not listed first: %v", page)
	}
	got, err = list.Call(t.Context(), json.RawMessage(`{"limit":1,"offset":1}`), nil)
	page = checkpointToolResult(t, got, err)
	if page["offset"].(float64) != 1 || page["total"].(float64) != 3 {
		t.Fatalf("second page=%v", page)
	}

	raw, _ = json.Marshal(map[string]string{"checkpoint_id": ids[1]})
	got, err = del.Call(t.Context(), raw, nil)
	deleted := checkpointToolResult(t, got, err)
	if deleted["changed"] != true || deleted["deleted"] != true {
		t.Fatalf("delete=%v", deleted)
	}
	got, err = del.Call(t.Context(), raw, nil)
	repeated := checkpointToolResult(t, got, err)
	if repeated["changed"] != false || repeated["deleted"] != true {
		t.Fatalf("repeat delete=%v", repeated)
	}
	got, err = read.Call(t.Context(), raw, nil)
	if err != nil || !got.IsError {
		t.Fatalf("deleted checkpoint remained readable: %s err=%v", got.Flatten(), err)
	}
	got, err = list.Call(t.Context(), json.RawMessage(`{"limit":10}`), nil)
	page = checkpointToolResult(t, got, err)
	if page["total"].(float64) != 2 || page["count"].(float64) != 2 || page["has_more"] != false {
		t.Fatalf("list after delete=%v", page)
	}
	var events int
	if err := r.P.DB.QueryRow(`SELECT count(*) FROM events WHERE kind IN
 ('command_checkpoint_saved','command_checkpoint_edited','command_checkpoint_deleted')`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 5 {
		t.Fatalf("checkpoint events=%d, want 3 saves + 1 edit + 1 delete", events)
	}
}
