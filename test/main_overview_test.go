package test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
)

func TestMainConversationHistory(t *testing.T) {
	started := make(chan agent.LocalTurn, 10)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		started <- v
		<-ctx.Done()
		return "", ctx.Err()
	})
	check(t, r.PauseFromUI(true))
	if _, err := r.SendFiles("main", "   ", nil); err == nil {
		t.Fatal("empty message accepted")
	}
	if o, err := r.Options(); err != nil || !o.Paused {
		t.Fatal("invalid input resumed project")
	}
	_, err := r.SendFiles("main", "test", []project.Upload{{Name: "paper.txt", Data: []byte("sample")}})
	check(t, err)
	main := receiveTurn(t, started)
	if o, err := r.Options(); err != nil || o.Paused {
		t.Fatal("manual upload did not start project")
	}
	call := func(name string, args map[string]string) string {
		if args == nil {
			args = map[string]string{}
		}
		return reviewCall(t, main, name, args, false)
	}
	var c project.Challenge
	check(t, json.Unmarshal([]byte(call("conversation_create", map[string]string{"name": "paper", "category": "demo", "description": "check"})), &c))
	child := receiveTurn(t, started)
	byID := map[string]string{"challenge_id": c.ID}
	byMember := map[string]string{"session_id": child.ID}
	if !strings.Contains(call("conversation_list", nil), c.ID) || !strings.Contains(call("conversation_get", byID), "paper") || !strings.Contains(call("session_list", byID), child.ID) || !strings.Contains(call("session_status", byMember), "running") {
		t.Fatal("missing conversation or member")
	}
	if !strings.Contains(call("project_status", nil), `"conversations":1`) || !strings.Contains(call("project_usage", byID), `"sessions":1`) {
		t.Fatal("bad counters")
	}
	if !strings.Contains(call("read_file", map[string]string{"area": "source", "challenge_id": c.ID, "path": "attachments/paper.txt"}), "sample") {
		t.Fatal("missing original")
	}
	call("list_files", map[string]string{"area": "shared", "challenge_id": c.ID, "path": "."})
	reviewCall(t, main, "read_file", map[string]string{"area": "work", "challenge_id": c.ID, "path": "note"}, true)
	reviewCall(t, main, "read_file", map[string]string{"area": "source", "challenge_id": c.ID, "path": "../project.db"}, true)
	reviewCall(t, child, "send_message", map[string]string{"session_id": "main", "message": "sample report"}, false)
	for range 210 {
		check(t, r.P.Emit("usage", c.ID, child.ID, "noise"))
	}
	if !strings.Contains(call("inbox", byID), "sample report") {
		t.Fatal("noisy events displaced the report")
	}
	if !strings.Contains(call("session_history", byMember), "paper") {
		t.Fatal("missing history")
	}
	call("delivery_history", byID)
	before := int64(1 << 52)
	for i := 0; i < 2; i++ {
		var page struct {
			Items []project.Event
			Next  int64 `json:"next_before"`
		}
		for _, tool := range main.Tools {
			if tool.Name() == "project_events" {
				raw, _ := json.Marshal(map[string]any{"before": before, "limit": 3})
				v, e := tool.Call(t.Context(), raw, nil)
				check(t, e)
				check(t, json.Unmarshal([]byte(v.Flatten()), &page))
			}
		}
		if len(page.Items) != 3 || page.Next != page.Items[2].ID || page.Items[0].ID >= before {
			t.Fatal("event pagination failed", page)
		}
		before = page.Next
	}
}
