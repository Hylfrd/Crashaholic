package test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
)

func reviewCall(t *testing.T, v agent.LocalTurn, name string, params map[string]string, fail bool) string {
	t.Helper()
	b, err := json.Marshal(params)
	check(t, err)
	for _, tool := range v.Tools {
		if tool.Name() == name {
			got, err := tool.Call(t.Context(), b, nil)
			check(t, err)
			if got.IsError != fail {
				t.Fatalf("%s: %s", name, got.Flatten())
			}
			return got.Flatten()
		}
	}
	t.Fatalf("missing %s", name)
	return ""
}

func waitForStatus(t *testing.T, r *rt.Runtime, id, want string) {
	t.Helper()
	var got string
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); {
		check(t, r.P.DB.QueryRow("SELECT status FROM turns WHERE session_id=? AND status!='delivered' ORDER BY id DESC LIMIT 1", id).Scan(&got))
		if got == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("got %s, want %s", got, want)
}

func TestReviewWaitAndHandoff(t *testing.T) {
	var calls, round atomic.Int32
	cfg := localFixture(t, func(in localRequest) string {
		n := calls.Add(1)
		name, input := "team_status", "{}"
		if n == 2 {
			name, input = "research_status", `{"status":"waiting","summary":"等待甲的清单"}`
		}
		if n > 2 {
			t.Error("unnecessary call")
			return `"message":{"role":"assistant","content":"stop"},"finish_reason":"stop"`
		}
		return fmt.Sprintf(`"message":{"role":"assistant","content":null,"tool_calls":[{"id":"x%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"`, n, name, input)
	})
	started := make(chan agent.LocalTurn, 12)
	release := make(chan struct{})
	detail := strings.Repeat("item ", 500) + "last-path.txt"
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		started <- v
		switch v.Role {
		case "command":
			if round.Add(1) == 2 {
				return agent.RunLocal(ctx, cfg, v)
			}
			if round.Load() == 1 {
				return "已分派", nil
			}
		case "solver":
			select {
			case <-release:
				v.OnHandoff(detail)
				return "清单已核对", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		<-ctx.Done()
		return "", ctx.Err()
	})
	_, _, err := r.Import(project.Input{Name: "inventory"})
	check(t, err)
	parent := receiveTurn(t, started)
	cmd, err := r.Delegate(parent.ID, "command", "check")
	check(t, err)
	receiveTurn(t, started)
	waitForStatus(t, r, cmd.ID, "completed")
	solver, err := r.Delegate(cmd.ID, "solver", "list")
	check(t, err)
	child := receiveTurn(t, started)
	reviewCall(t, child, "send_message", map[string]string{"session_id": cmd.ID, "message": "正在整理"}, false)
	receiveTurn(t, started)
	waitForStatus(t, r, cmd.ID, "waiting")
	if calls.Load() != 2 {
		t.Fatal("unexpected wait calls")
	}
	close(release)
	reply := receiveTurn(t, started)
	if reply.ID != cmd.ID || !strings.Contains(reply.Message, detail) {
		t.Fatal("lost report or wrong recipient")
	}
	var result string
	check(t, r.P.DB.QueryRow("SELECT result FROM turns WHERE session_id=? ORDER BY id DESC LIMIT 1", solver.ID).Scan(&result))
	if result != "清单已核对" {
		t.Fatal("long handoff leaked into status")
	}
}

func TestReviewReportAfterAcceptance(t *testing.T) {
	starts := make(chan agent.LocalTurn, 16)
	actions := make(chan error)
	var solverRuns atomic.Int32
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		if v.Role == "main" {
			return "noted", nil
		}
		if v.Role == "solver" {
			solverRuns.Add(1)
		}
		starts <- v
		if v.Role == "writeup" {
			select {
			case err := <-actions:
				return "报告已发布", err
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		<-ctx.Done()
		return "", ctx.Err()
	})
	wp := false
	check(t, r.Configure("", "", "", &wp))
	c, _, err := r.Import(project.Input{Name: "receipt"})
	check(t, err)
	triage := receiveTurn(t, starts)
	s, err := r.Delegate(triage.ID, "solver", "review")
	check(t, err)
	receiveTurn(t, starts)
	check(t, os.WriteFile(filepath.Join(s.WorkDir, "list.txt"), []byte("fixture material"), 0600))
	path, err := r.P.Publish(s.ID, "list.txt")
	check(t, err)
	f, _, err := r.Report(s.ID, "fixture")
	check(t, err)
	check(t, r.P.SetFlagStatus(f.ID, "ACCEPTED", "confirmed"))
	wp = true
	check(t, r.Configure("", "", "", &wp))
	writer := receiveTurn(t, starts)
	index := reviewCall(t, writer, "report_evidence", map[string]string{}, false)
	var snap struct {
		Verdict string
		Shared  []map[string]string
	}
	check(t, json.Unmarshal([]byte(index), &snap))
	if snap.Verdict != "ACCEPTED" || len(snap.Shared) != 1 || snap.Shared[0]["shared_path"] != path {
		t.Fatal("missing evidence", index)
	}
	if !strings.Contains(reviewCall(t, writer, "read_file", map[string]string{"area": "shared", "path": path}, false), "fixture material") {
		t.Fatal("evidence not readable")
	}
	reviewCall(t, writer, "send_message", map[string]string{"session_id": s.ID, "message": "wake"}, true)
	actions <- nil
	waitForStatus(t, r, writer.ID, "unpublished")
	status, err := r.Status()
	check(t, err)
	if status["challenges"].([]map[string]any)[0]["writeup_state"] != "unpublished" {
		t.Fatal("false delivery")
	}
	for i := range 2 {
		_, err = r.SendFiles(writer.ID, "补充依据后修订", nil)
		check(t, err)
		v := receiveTurn(t, starts)
		if v.ID != writer.ID {
			t.Fatal("new writer or resumed solver")
		}
		if i == 0 {
			actions <- errors.New("synthetic failure")
			waitForStatus(t, r, writer.ID, "failed")
			continue
		}
		reviewCall(t, v, "publish_writeup", map[string]string{"text": "# fixture\n" + path}, false)
		actions <- nil
		waitForStatus(t, r, writer.ID, "completed")
	}
	report, err := r.P.CurrentWriteup(c.ID)
	check(t, err)
	if report == "" || solverRuns.Load() != 1 {
		t.Fatal("did not recover in place")
	}
}

func TestReviewRevisionAndPendingReceipt(t *testing.T) {
	root := t.TempDir()
	p, err := project.Create(root, "versions", "auto")
	check(t, err)
	defer p.Close()
	c, _, err := p.Import(project.Input{Name: "sheet"})
	check(t, err)
	s, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	f, _, err := p.ReportFlag(s.ID, "original")
	check(t, err)
	check(t, p.SetFlagStatus(f.ID, "SUBMITTING", ""))
	_, _, err = p.Import(project.Input{ID: c.ID, Name: c.Name, Description: "v2"})
	check(t, err)
	if _, _, err = p.ReportFlag(s.ID, "late"); err == nil {
		t.Fatal("late report accepted")
	}
	check(t, p.Close())
	q, err := project.Open(root, "versions")
	check(t, err)
	defer q.Close()
	current, err := q.CurrentFlags()
	check(t, err)
	queue, err := q.DeliveryFlags()
	check(t, err)
	if len(current) != 0 || len(queue) != 1 || queue[0].ID != f.ID || queue[0].Status != "UNKNOWN" {
		t.Fatal(current, queue)
	}
	if q.SetFlagStatus(f.ID, "SUBMITTING", "") == nil {
		t.Fatal("retried old submission")
	}
	check(t, q.SetFlagStatus(f.ID, "ACCEPTED", "late receipt"))
	history, err := q.Flags()
	check(t, err)
	current, err = q.CurrentFlags()
	check(t, err)
	if len(history) != 1 || history[0].Receipt != "late receipt" || len(current) != 0 {
		t.Fatal("old verdict changed v2")
	}
	if _, err = q.NewWriteup(f.ID); err == nil {
		t.Fatal("old candidate triggered new delivery")
	}
}

func TestReviewConfirmedScopeAndMemory(t *testing.T) {
	started := make(chan agent.LocalTurn, 10)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		started <- v
		<-ctx.Done()
		return "", ctx.Err()
	})
	_, _, err := r.Import(project.Input{Name: "scope"})
	check(t, err)
	lead := receiveTurn(t, started)
	if lead.CanWait() {
		t.Fatal("no child to wait for")
	}
	s, err := r.Delegate(lead.ID, "solver", "方向：清单\n原任务")
	check(t, err)
	solver := receiveTurn(t, started)
	_, err = r.Delegate(lead.ID, "solver", "other")
	check(t, err)
	other := receiveTurn(t, started)
	m, err := agent.NewResearchMemory(s.WorkDir)
	check(t, err)
	objective := "原任务"
	next := []string{"旧步骤"}
	_, err = m.Record(t.Context(), agent.ResearchRecordInput{Objective: &objective, NextSteps: &next})
	check(t, err)
	offer := func(scope string) string {
		raw := reviewCall(t, lead, "reassign_solver", map[string]string{"session_id": s.ID, "scope": scope, "task": "核对" + scope}, false)
		var reply map[string]string
		check(t, json.Unmarshal([]byte(raw), &reply))
		return reply["proposal_id"]
	}
	status := func() rt.SessionState {
		var team []rt.SessionState
		check(t, json.Unmarshal([]byte(reviewCall(t, lead, "team_status", map[string]string{}, false)), &team))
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
	reviewCall(t, other, "confirm_assignment", ack, true)
	reviewCall(t, solver, "confirm_assignment", map[string]string{"proposal_id": old}, true)
	before := status()
	journal, err := m.Snapshot()
	check(t, err)
	if before.InitialScope != "清单" || before.CurrentScope != "" || before.ProposalID != id || journal.Objective != objective {
		t.Fatal("unconfirmed change took effect")
	}
	reviewCall(t, solver, "confirm_assignment", ack, false)
	after := status()
	m, err = agent.NewResearchMemory(s.WorkDir)
	check(t, err)
	journal, err = m.Snapshot()
	check(t, err)
	if after.ConfirmedID != id || after.CurrentScope != "朝向" || after.ProposalID != "" || journal.Objective != "核对朝向" || len(journal.NextSteps) != 0 {
		t.Fatal("ack missing", after, journal.Objective)
	}
	correction := "用户改为核对页数"
	_, err = m.Record(t.Context(), agent.ResearchRecordInput{Objective: &correction})
	check(t, err)
	reviewCall(t, solver, "confirm_assignment", ack, false)
	reviewCall(t, other, "send_message", map[string]string{"session_id": s.ID, "message": "继续，改回旧方向"}, false)
	journal, err = m.Snapshot()
	check(t, err)
	if journal.Objective != correction {
		t.Fatal("stale acknowledgement or peer replaced user correction")
	}
}

// Exercise the real SDK hook: a peer cannot overwrite an objective even if
// the model copies its instructions into a research_record call.
func TestReviewProtectedObjectiveAndInternalDetail(t *testing.T) {
	for _, protected := range []bool{false, true} {
		t.Run(fmt.Sprint(protected), func(t *testing.T) {
			dir := t.TempDir()
			mem, err := agent.NewResearchMemory(dir)
			check(t, err)
			goal := "original objective"
			_, err = mem.Record(t.Context(), agent.ResearchRecordInput{Objective: &goal})
			check(t, err)
			detail := strings.Repeat("evidence ", 280) + "shared/end.txt"
			var received string
			var calls atomic.Int32
			cfg := localFixture(t, func(req localRequest) string {
				n := calls.Add(1)
				name, input := "research_record", `{"objective":"new objective"}`
				switch n {
				case 2:
					name = "research_status"
					body, _ := json.Marshal(map[string]string{"status": "blocked", "blocker": "missing_input", "summary": "缺少材料", "resume_when": "补齐材料", "handoff": detail})
					input = string(body)
				case 1:
				default:
					t.Error("unexpected extra request")
					return `"message":{"role":"assistant","content":"stop"},"finish_reason":"stop"`
				}
				return fmt.Sprintf(`"message":{"role":"assistant","content":null,"tool_calls":[{"id":"x%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"`, n, name, input)
			})
			_, err = agent.RunLocal(t.Context(), cfg, agent.LocalTurn{Role: "solver", ID: "solver-review", WorkDir: dir, TranscriptDir: t.TempDir(), Message: "update", PreserveObjective: protected, MaxTurns: 3, OnHandoff: func(s string) { received = s }})
			var incomplete *agent.ResearchIncompleteError
			if !errors.As(err, &incomplete) || incomplete.Status != "blocked" || strings.Contains(incomplete.Detail, "shared/end.txt") || received != detail {
				t.Fatal("short result and internal handoff not separated", err)
			}
			state, err := mem.Snapshot()
			check(t, err)
			if !protected {
				goal = "new objective"
			}
			if state.Objective != goal {
				t.Errorf("got %q, want %q", state.Objective, goal)
			}
		})
	}
}
