package test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
)

func TestAssignmentVisibilityAndCapacity(t *testing.T) {
	started := make(chan agent.LocalTurn, 8)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		started <- v
		<-ctx.Done()
		return "", ctx.Err()
	})
	c, _, err := r.Import(project.Input{Name: "拼图"})
	check(t, err)
	triage := receiveTurn(t, started)
	check(t, r.SetSolverLimit(c.ID, 2))
	command, err := r.Delegate(triage.ID, "command", "负责材料核对")
	check(t, err)
	lead := receiveTurn(t, started)
	call := func(name string, args map[string]string) string {
		t.Helper()
		raw, err := json.Marshal(args)
		check(t, err)
		for _, v := range lead.Tools {
			if v.Name() != name {
				continue
			}
			res, err := v.Call(t.Context(), raw, nil)
			check(t, err)
			if res.IsError {
				t.Fatal(res.Flatten())
			}
			return res.Flatten()
		}
		t.Fatalf("missing %s", name)
		return ""
	}
	delegate := func(task string) string {
		var got struct {
			ID string `json:"session_id"`
		}
		check(t, json.Unmarshal([]byte(call("delegate_agent", map[string]string{"role": "solver", "task": task})), &got))
		return got.ID
	}
	a := delegate("方向：核对编号与缺片\n只给甲的工作说明")
	b := delegate("方向：核对朝向\n只给乙的工作说明")
	running := map[string]bool{}
	for range 2 {
		running[receiveTurn(t, started).ID] = true
	}
	if a == b || !running[a] || !running[b] {
		t.Fatal("two independent assignments did not run concurrently")
	}
	// A correction is neither a new assignment nor a public replacement title.
	call("send_message", map[string]string{"session_id": a, "message": "方向：私下补充"})
	third := delegate("未标明方向的工作说明")
	status := func() map[string]rt.SessionState {
		raw := call("team_status", map[string]string{})
		if strings.Contains(raw, "工作说明") || strings.Contains(raw, "私下补充") {
			t.Fatal("private assignment leaked into team_status")
		}
		var members []rt.SessionState
		check(t, json.Unmarshal([]byte(raw), &members))
		got := map[string]rt.SessionState{}
		for _, s := range members {
			got[s.ID] = s
		}
		return got
	}
	st := status()
	if st[lead.ID].SolverLimit != 2 || st[triage.ID].SolverLimit != 2 || st[a].InitialScope != "核对编号与缺片" || st[b].InitialScope != "核对朝向" ||
		st[a].State != "running" || st[a].Pending != 1 || st[third].InitialScope != "" || st[third].State != "queued" || st[third].Parent != command.ID {
		t.Fatalf("unexpected team: %+v", st)
	}
	check(t, r.SetSolverLimit(c.ID, 3))
	if receiveTurn(t, started).ID != third || status()[lead.ID].SolverLimit != 3 {
		t.Fatal("active Command did not see the updated limit or queued member")
	}
}
