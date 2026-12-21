package test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/norma/tool"
)

// Drive the real SQLite scheduler and SDK with a local model. Send one
// message during inference, another in a tool, and require a single turn.
func TestLiveMailDuringTurn(t *testing.T) {
	starts := make(chan agent.LocalTurn, 8)
	replies := make(chan error, 2)
	var count atomic.Int32
	var send func(string) error
	ready := make(chan struct{})
	cfg := localFixture(t, func(req localRequest) string {
		<-ready
		switch count.Add(1) {
		case 1:
			if err := send("during-inference"); err != nil {
				t.Error(err)
			}
			return `"message":{"role":"assistant","content":null,"tool_calls":[{"id":"one","type":"function","function":{"name":"sample","arguments":"{}"}},{"id":"two","type":"function","function":{"name":"sample","arguments":"{}"}}]},"finish_reason":"tool_calls"`
		case 2:
			raw, _ := json.Marshal(req.Messages)
			s := string(raw)
			if strings.Count(s, "during-inference") != 1 || strings.Count(s, "during-tool") != 1 || strings.Index(s, "during-inference") < strings.LastIndex(s, "tool_call_id") || strings.Index(s, "during-tool") < strings.Index(s, "during-inference") {
				t.Errorf("missing, duplicate or out-of-order mail: %s", s)
			}
		default:
			t.Error("unnecessary model call")
		}
		return `"message":{"role":"assistant","content":"received"},"finish_reason":"stop"`
	})
	var tools atomic.Int32
	sample := tool.Build(tool.Spec{Name: "sample", Schema: map[string]any{"type": "object"}, Concurrent: func(json.RawMessage) bool { return true }, Run: func(ctx context.Context, in json.RawMessage, tc *tool.ToolContext) (tool.Result, error) {
		if tools.Add(1) == 1 {
			if err := send("during-tool"); err != nil {
				return tool.Result{}, err
			}
		}
		return tool.Text("value"), nil
	}})
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if v.Role != "main" {
			<-ctx.Done()
			return "", ctx.Err()
		}
		v.Tools = []tool.CoreTool{sample}
		result, err := agent.RunLocal(ctx, cfg, v)
		replies <- err
		return result, err
	})
	_, _, err := r.Import(project.Input{Name: "mail"})
	check(t, err)
	from := receiveTurn(t, starts)
	send = func(msg string) error {
		for _, v := range from.Tools {
			if v.Name() != "send_message" {
				continue
			}
			b, _ := json.Marshal(map[string]string{"session_id": "main", "message": msg})
			res, err := v.Call(t.Context(), b, nil)
			if err != nil {
				return err
			}
			if res.IsError {
				return fmt.Errorf("send_message: %s", res.Flatten())
			}
			return nil
		}
		return fmt.Errorf("missing messenger")
	}
	close(ready)
	_, err = r.Send("main", "process data")
	check(t, err)
	main := receiveTurn(t, starts)
	select {
	case err := <-replies:
		check(t, err)
	case <-time.After(8 * time.Second):
		t.Fatal("inference did not finish")
	}
	var delivered int
	check(t, r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE session_id=? AND status='delivered'", main.ID).Scan(&delivered))
	if delivered != 2 || tools.Load() != 2 || count.Load() != 2 {
		t.Fatalf("delivered %d tools %d model calls %d", delivered, tools.Load(), count.Load())
	}
	raw, err := os.ReadFile(filepath.Join(main.TranscriptDir, main.ID+".jsonl"))
	check(t, err)
	if strings.Count(string(raw), "during-inference") != 1 {
		t.Fatal("message missing or duplicated in transcript")
	}
}

func TestLiveReportRespectsQueueOrder(t *testing.T) {
	starts := make(chan agent.LocalTurn, 8)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		if v.Role == "solver" {
			return "a result", nil
		}
		<-ctx.Done()
		return "", ctx.Err()
	})
	_, _, err := r.Import(project.Input{Name: "reports"})
	check(t, err)
	owner := receiveTurn(t, starts)
	child, err := r.Delegate(owner.ID, "solver", "first")
	check(t, err)
	receiveTurn(t, starts)
	deadline := time.Now().Add(3 * time.Second)
	var batch []agent.TurnMessage
	for len(batch) == 0 {
		batch = owner.Inbox.Peek(t.Context(), 0)
		if time.Now().After(deadline) {
			t.Fatal("no inline report")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(batch) != 1 || !strings.Contains(batch[0].Text, child.ID) {
		t.Fatal("missing child identity")
	}
	_, err = r.SendFiles(owner.ID, "please wait", nil)
	check(t, err)
	_, err = r.Delegate(owner.ID, "solver", "second")
	check(t, err)
	receiveTurn(t, starts)
	deadline = time.Now().Add(3 * time.Second)
	for {
		var queued int
		check(t, r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE session_id=? AND status='queued' AND request_key LIKE 'report:%'", owner.ID).Scan(&queued))
		if queued == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second report missing")
		}
		time.Sleep(5 * time.Millisecond)
	}
	owner.Inbox.Delivered(batch[0].ID)
	if len(owner.Inbox.Peek(t.Context(), 0)) != 0 {
		t.Fatal("skipped user input to deliver second report")
	}
}
