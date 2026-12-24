package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
)

type objectiveFixture struct {
	llm.Provider
	sawPeer bool
}

func (f *objectiveFixture) ResearchModel() string { return "local-fixture" }

func (f *objectiveFixture) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	for _, m := range req.Messages {
		f.sawPeer = f.sawPeer || strings.Contains(m.Text(), "peer-note")
	}
	return llm.Message{}, "end_turn", llm.Usage{}, nil
}

func TestObjectiveAndCriteriaStayProtectedAfterInlineMail(t *testing.T) {
	ctx := WithResearchOptimization(t.Context(), true)
	root := t.TempDir()
	provider := &objectiveFixture{}
	open := func(task string, mail *liveMail) *agentcore.Options {
		t.Helper()
		opts := &agentcore.Options{Provider: meterProvider(ctx, provider, mail)}
		if err := AttachResearchRuntime(ctx, opts, "", root, task); err != nil {
			t.Fatal(err)
		}
		run, err := attachCTFResearch(ctx, opts, "solver", task)
		if err != nil {
			t.Fatal(err)
		}
		run.preserveObjective = task == ""
		return opts
	}
	record := func(opts *agentcore.Options, input string, deny bool) {
		t.Helper()
		blocked, why, _ := opts.Hooks.PreToolUse(ctx, "research_record", []byte(input))
		if blocked != deny {
			t.Fatalf("record %s blocked=%v: %s", input, blocked, why)
		}
		if blocked {
			return
		}
		for _, tool := range opts.Tools {
			if tool.Name() == "research_record" {
				got, err := tool.Call(ctx, json.RawMessage(input), nil)
				if err != nil || got.IsError {
					t.Fatalf("record failed: %v %s", err, got.Flatten())
				}
				return
			}
		}
		t.Fatal("research_record not registered")
	}
	acked := false
	mail := newLiveMail(&TurnInbox{
		Peek: func(context.Context, int64) []TurnMessage {
			if acked {
				return nil
			}
			return []TurnMessage{{ID: 42, Text: "peer-note"}}
		},
		Delivered: func(id int64) { acked = id == 42 },
	})
	direct := open("correct the record", mail)
	req := llm.CompletionRequest{Tools: []llm.ToolSchema{{Name: "research_record"}}}
	run := func() {
		t.Helper()
		if _, _, _, err := direct.Provider.Complete(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if acked {
		t.Fatal("peer data was folded into the initial direct correction")
	}
	record(direct, `{"objective":"inventory","completion_criteria":["all rows"]}`, false)
	run()
	if !acked || !provider.sawPeer {
		t.Fatal("mail was not delivered on the next request")
	}
	for _, opts := range []*agentcore.Options{direct, open("", nil)} {
		// Repeating the already recorded scope is harmless and must not waste
		// a continuation turn on a protection error.
		record(opts, `{"objective":"inventory"}`, false)
		record(opts, `{"completion_criteria":["all rows"],"next_steps":["check rows"]}`, false)
		record(opts, `{"objective":"rewrite"}`, true)
		record(opts, `{"completion_criteria":[]}`, true)
		record(opts, `{"completion_criteria":["one row"],"next_steps":["other"]}`, true)
		record(opts, `{"next_steps":["check rows"]}`, false)
	}
	mem, err := NewResearchMemory(root)
	if err != nil {
		t.Fatal(err)
	}
	state, err := mem.Snapshot()
	if err != nil || state.Objective != "inventory" || !slices.Equal(state.CompletionCriteria, []string{"all rows"}) || !slices.Equal(state.NextSteps, []string{"check rows"}) {
		t.Fatalf("lost original scope or progress: %+v %v", state, err)
	}
	record(open("new user request", nil), `{"objective":"recount","completion_criteria":["two passes"]}`, false)
}
