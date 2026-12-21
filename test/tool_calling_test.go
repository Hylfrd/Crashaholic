package test

import (
	"context"
	"encoding/json"
	"fmt"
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
	c, _, err := r.Import(project.Input{Name: "sample", Description: "first\n第二行\nlast"})
	check(t, err)
	topic := receiveTurn(t, turns)
	_, err = r.Send("main", "sample")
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
	limit := get(main, "solver_limit")
	for _, v := range []string{"0", "5", `"2"`, "2"} {
		input := fmt.Sprintf(`{"challenge_id":%q,"count":%s}`, c.ID, v)
		result, e := limit.Call(t.Context(), json.RawMessage(input), nil)
		check(t, e)
		if result.IsError == (v == "2") {
			t.Errorf("unexpected result for %s: %s", input, result.Flatten())
		}
	}
}
