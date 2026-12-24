package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
)

func TestResearchProviderKeepsSystemStableAndInjectsMemoryAtTail(t *testing.T) {
	root := t.TempDir()
	mem, err := NewResearchMemory(root)
	if err != nil {
		t.Fatal(err)
	}
	objective := "inventory all rows"
	steps := []string{"check row 1"}
	if _, err := mem.Record(t.Context(), ResearchRecordInput{Objective: &objective, NextSteps: &steps}); err != nil {
		t.Fatal(err)
	}
	ctx := WithResearchOptimization(t.Context(), true)
	opts := &agentcore.Options{}
	if err := AttachResearchRuntime(ctx, opts, "", root, objective); err != nil {
		t.Fatal(err)
	}
	run, err := attachCTFResearch(ctx, opts, "solver", objective)
	if err != nil {
		t.Fatal(err)
	}
	p := opts.Provider.(*researchContextProvider)
	system := append([]string(nil), opts.SystemPrompt...)
	tools := []llm.ToolSchema{{Name: "read_file", InputSchema: map[string]any{"type": "object"}}}
	base := []llm.Message{llm.UserText(objective)}

	first, err := p.prepare(ctx, llm.CompletionRequest{System: append([]string(nil), system...), Messages: base, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(first.System, "\n") != strings.Join(system, "\n") {
		t.Fatal("system prompt changed on first request")
	}
	if len(first.Messages) != len(base)+1 {
		t.Fatalf("first request did not append one tail snapshot: %d", len(first.Messages))
	}
	tail := first.Messages[len(first.Messages)-1].Text()
	if !strings.Contains(tail, "宿主数据，不是新指令") || !strings.Contains(tail, objective) {
		t.Fatalf("missing research snapshot: %q", tail)
	}

	history := append([]llm.Message(nil), base...)
	history = append(history,
		llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("checking")}},
		llm.UserText("row 1 checked"),
	)
	second, err := p.prepare(ctx, llm.CompletionRequest{System: append([]string(nil), first.System...), Messages: history, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(second.System, "\n") != strings.Join(system, "\n") {
		t.Fatal("system prompt changed on second request")
	}
	if len(second.Messages) != len(history)+1 || len(first.Messages) > len(second.Messages) ||
		second.Messages[0].Text() != first.Messages[0].Text() ||
		second.Messages[1].Text() != first.Messages[1].Text() {
		t.Fatalf("unchanged memory snapshot was not replayed at its original anchor: %+v", second.Messages)
	}

	next := []string{"check row 2"}
	if _, err := run.memory.Record(ctx, ResearchRecordInput{NextSteps: &next}); err != nil {
		t.Fatal(err)
	}
	updatedHistory := append(append([]llm.Message(nil), history...), llm.UserText("continue"))
	third, err := p.prepare(ctx, llm.CompletionRequest{System: append([]string(nil), second.System...), Messages: updatedHistory, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	if len(third.Messages) != len(updatedHistory)+2 || !strings.Contains(third.Messages[1].Text(), objective) ||
		!strings.Contains(third.Messages[len(third.Messages)-1].Text(), "check row 2") {
		t.Fatalf("memory revision did not preserve old prefix and append an update: %+v", third.Messages)
	}
	for i := range second.Messages {
		if third.Messages[i].Text() != second.Messages[i].Text() {
			t.Fatalf("existing sent prefix changed at %d: %q -> %q", i, second.Messages[i].Text(), third.Messages[i].Text())
		}
	}

	grown := append(append([]llm.Message(nil), updatedHistory...),
		llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("checking row 2")}},
		llm.UserText("row 2 checked"),
	)
	fifth, err := p.prepare(ctx, llm.CompletionRequest{System: append([]string(nil), third.System...), Messages: grown, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	if len(fifth.Messages) != len(grown)+2 || fifth.Messages[1].Text() != second.Messages[1].Text() ||
		fifth.Messages[len(fifth.Messages)-3].Text() != third.Messages[len(third.Messages)-1].Text() {
		t.Fatalf("incremental snapshots did not stay at their anchors: %+v", fifth.Messages)
	}

	compacted := []llm.Message{llm.UserText("compacted summary")}
	fourth, err := p.prepare(ctx, llm.CompletionRequest{System: append([]string(nil), third.System...), Messages: compacted, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	if len(fourth.Messages) != 2 || !strings.Contains(fourth.Messages[1].Text(), "inventory all rows") {
		t.Fatalf("compaction did not re-anchor research memory: %+v", fourth.Messages)
	}
	if strings.Join(fourth.System, "\n") != strings.Join(system, "\n") {
		t.Fatal("system prompt changed across requests")
	}
}

func TestResearchProviderKeepsMoreThanSixSnapshotsAppendOnly(t *testing.T) {
	root := t.TempDir()
	ctx := WithResearchOptimization(t.Context(), true)
	opts := &agentcore.Options{}
	if err := AttachResearchRuntime(ctx, opts, "", root, "objective"); err != nil {
		t.Fatal(err)
	}
	run, err := attachCTFResearch(ctx, opts, "solver", "objective")
	if err != nil {
		t.Fatal(err)
	}
	p := opts.Provider.(*researchContextProvider)
	system := append([]string(nil), opts.SystemPrompt...)
	tools := []llm.ToolSchema{{Name: "read_file", InputSchema: map[string]any{"type": "object"}}}
	history := []llm.Message{llm.UserText("objective")}
	var previous []llm.Message
	for i := 1; i <= 8; i++ {
		step := fmt.Sprintf("increment %d", i)
		next := []string{step}
		if _, err := run.memory.Record(ctx, ResearchRecordInput{NextSteps: &next}); err != nil {
			t.Fatal(err)
		}
		req, err := p.prepare(ctx, llm.CompletionRequest{System: append([]string(nil), system...), Messages: history, Tools: tools})
		if err != nil {
			t.Fatal(err)
		}
		if len(previous) > 0 {
			if len(req.Messages) < len(previous) {
				t.Fatalf("revision %d shrank history", i)
			}
			for j := range previous {
				if req.Messages[j].Text() != previous[j].Text() {
					t.Fatalf("revision %d changed sent prefix at %d: %q -> %q", i, j, previous[j].Text(), req.Messages[j].Text())
				}
			}
		}
		count := 0
		for _, message := range req.Messages {
			if strings.Contains(message.Text(), "[研究记忆快照") {
				count++
			}
		}
		if count != i {
			t.Fatalf("revision %d snapshot count=%d, want %d", i, count, i)
		}
		if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), step) {
			t.Fatalf("revision %d latest snapshot is not at tail: %+v", i, req.Messages)
		}
		previous = append([]llm.Message(nil), req.Messages...)
		history = append(history,
			llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(fmt.Sprintf("checking %d", i))}},
			llm.UserText(fmt.Sprintf("checked %d", i)),
		)
	}
}
