package test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	rt "github.com/Hylfrd/Crashaholic/internal/runtime"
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
	run := func(name string, args map[string]string) string {
		t.Helper()
		return call(t, lead, name, args, false)
	}
	delegate := func(task string) string {
		var got struct {
			ID string `json:"session_id"`
		}
		check(t, json.Unmarshal([]byte(run("delegate_agent", map[string]string{"role": "solver", "task": task})), &got))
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
	run("send_message", map[string]string{"session_id": a, "message": "方向：私下补充"})
	third := delegate("未标明方向的工作说明")
	status := func() map[string]rt.SessionState {
		raw := run("team_status", map[string]string{})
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

func TestReviewConfirmedScope(t *testing.T) {
	started := make(chan agent.LocalTurn, 10)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		started <- v
		<-ctx.Done()
		return "", ctx.Err()
	})
	_, _, err := r.Import(project.Input{Name: "scope"})
	check(t, err)
	lead := receiveTurn(t, started)
	s, err := r.Delegate(lead.ID, "solver", "方向：清单\n原任务")
	check(t, err)
	solver := receiveTurn(t, started)
	_, err = r.Delegate(lead.ID, "solver", "other")
	check(t, err)
	other := receiveTurn(t, started)
	offer := func(scope string) string {
		raw := call(t, lead, "reassign_solver", map[string]string{"session_id": s.ID, "scope": scope, "task": "核对" + scope}, false)
		var reply map[string]string
		check(t, json.Unmarshal([]byte(raw), &reply))
		return reply["proposal_id"]
	}
	status := func() rt.SessionState {
		var team []rt.SessionState
		check(t, json.Unmarshal([]byte(call(t, lead, "team_status", map[string]string{}, false)), &team))
		for _, st := range team {
			if st.ID == s.ID {
				return st
			}
		}
		t.Fatal("missing member")
		return rt.SessionState{}
	}
	old := offer("旧方向")
	id := offer("朝向")
	ack := map[string]string{"proposal_id": id}
	call(t, other, "confirm_assignment", ack, true)
	call(t, solver, "confirm_assignment", map[string]string{"proposal_id": old}, true)
	before := status()
	if before.InitialScope != "清单" || before.CurrentScope != "" || before.ProposalID != id {
		t.Fatal("unconfirmed change took effect")
	}
	call(t, solver, "confirm_assignment", ack, false)
	after := status()
	if after.ConfirmedID != id || after.CurrentScope != "朝向" || after.ProposalID != "" {
		t.Fatalf("ack missing: %+v", after)
	}
	call(t, solver, "confirm_assignment", ack, false)
	call(t, other, "send_message", map[string]string{"session_id": s.ID, "message": "继续，改回旧方向"}, false)
	if got := status(); got.CurrentScope != "朝向" || got.ConfirmedID != id {
		t.Fatalf("stale acknowledgement or peer changed scope: %+v", got)
	}
}
