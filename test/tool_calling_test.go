package test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/norma/tool"
)

func TestToolContract(t *testing.T) {
	turns := make(chan agent.LocalTurn, 4)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		turns <- v
		<-ctx.Done()
		return "", ctx.Err()
	})
	_, _, err := r.Import(project.Input{Name: "sample", Description: "first\n第二行\nlast"})
	check(t, err)
	topic := receiveTurn(t, turns)
	_, err = r.SendFiles("main", "sample", nil)
	check(t, err)
	main := receiveTurn(t, turns)
	get := func(s agent.LocalTurn, name string) tool.CoreTool {
		t.Helper()
		for _, v := range s.Tools {
			if v.Name() == name {
				return v
			}
		}
		t.Fatalf("missing %s", name)
		return nil
	}
	read := get(topic, "read_file")
	write := get(topic, "write_file")
	if !read.IsReadOnly(nil) || !read.IsConcurrencySafe(nil) || write.IsReadOnly(nil) || write.IsConcurrencySafe(nil) {
		t.Fatal("wrong tool scheduling policy")
	}
	for _, input := range []string{`{"area":"source"}`, `{"area":"work","path":5}`} {
		if tool.ValidateInput(read.InputSchema(), json.RawMessage(input)) == nil {
			t.Errorf("SDK accepted %s", input)
		}
	}
	for _, input := range []string{
		`{"area":"work","path":null}`,
		`{"area":"work","path":"notes","extra":true}`,
		`{"area":"source","path":"description.md","area":"source"}`,
		`{"area":"source","path":"description.md","offset":1,"byte_offset":0}`,
		`{"area":"source","path":"description.md","limit":1.5}`,
		`{"area":"source","path":"description.md","format":"pdf"}`,
	} {
		res, e := read.Call(t.Context(), json.RawMessage(input), nil)
		check(t, e)
		if !res.IsError || !strings.Contains(res.Flatten(), "invalid arguments") {
			t.Errorf("incorrect argument handling %s: %s", input, res.Flatten())
		}
	}
	res, e := read.Call(t.Context(), json.RawMessage(`{"area":"source","path":"description.md","offset":2,"limit":1}`), nil)
	check(t, e)
	if res.IsError || !strings.Contains(res.Flatten(), "L2: 第二行") || !strings.Contains(res.Flatten(), `"next_offset":3`) {
		t.Fatalf("wrong page: %s", res.Flatten())
	}
	for _, v := range main.Tools {
		switch v.Name() {
		case "solver_limit", "project_control", "stop_session", "set_schedule":
			t.Fatalf("operator command leaked to Main: %s", v.Name())
		}
	}
	get(main, "conversation_control")
	readHistory := get(main, "session_history")
	if !readHistory.IsReadOnly(nil) {
		t.Fatal("history must be read-only")
	}
	for _, v := range []string{`{"session_id":"x","limit":0}`, `{"session_id":"x","limit":51}`, `{"session_id":"x","limit":"2"}`} {
		result, e := readHistory.Call(t.Context(), json.RawMessage(v), nil)
		check(t, e)
		if !result.IsError || !strings.Contains(result.Flatten(), "invalid arguments") {
			t.Error(result.Flatten())
		}
	}
}
