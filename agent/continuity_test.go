package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
)

func TestResumeUsesLatestObjective(t *testing.T) {
	root := t.TempDir()
	ctx := WithResearchOptimization(t.Context(), true)
	open := func(task string) (*ctfResearchRun, *agentcore.Options) {
		opts := &agentcore.Options{}
		if err := AttachResearchRuntime(ctx, opts, "", root, task); err != nil {
			t.Fatal(err)
		}
		run, err := attachCTFResearch(ctx, opts, "solver", task)
		if err != nil {
			t.Fatal(err)
		}
		return run, opts
	}
	run, _ := open("order-date")
	goal := "arrival-date"
	next := []string{"review page 61"}
	if _, err := run.memory.Record(ctx, ResearchRecordInput{Objective: &goal, NextSteps: &next}); err != nil {
		t.Fatal(err)
	}
	run, opts := open("continue-only")
	state, err := run.memory.RunState()
	if err != nil || state == nil || state.Objective != goal {
		t.Fatalf("objective on reopen: %+v %v", state, err)
	}
	p := opts.Provider.(*researchContextProvider)
	req, err := p.prepare(ctx, llm.CompletionRequest{System: opts.SystemPrompt, Tools: []llm.ToolSchema{{Name: "read_file"}}})
	if err != nil {
		t.Fatal(err)
	}
	note, err := run.continuation()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(strings.Join(req.System, "\n"))
	for _, message := range req.Messages {
		b.WriteByte('\n')
		b.WriteString(message.Text())
	}
	b.WriteString(note)
	view := b.String()
	if strings.Count(view, goal) != 1 || strings.Count(view, next[0]) != 1 || strings.Contains(view, "continue-only") || strings.Contains(view, "order-date") {
		t.Fatal("conflicting or duplicated memory")
	}
}

func TestResearchPollEvidence(t *testing.T) {
	ctx := t.Context()
	mem, err := NewResearchMemory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := researchRuntime{memory: mem, attempts: map[string]*researchAttempt{}, researchTask: true}
	if id, _ := r.observe(ctx, "sleep", nil, "done", false); id != "" {
		t.Fatal("sleep became evidence")
	}
	id, _ := r.observe(ctx, "team_status", nil, "pending", false)
	repeat, _ := r.observe(ctx, "team_status", nil, "pending", false)
	change, _ := r.observe(ctx, "team_status", nil, "ready", false)
	failure, _ := r.observe(ctx, "team_status", nil, "ready", true)
	if id == "" || repeat != id || change == id || failure == change || failure == "" {
		t.Fatal("lost change or saved duplicate")
	}
	run := ctfResearchRun{memory: mem, startEvidence: 1}
	input, _ := json.Marshal(map[string]any{"status": "completed", "summary": "reviewed", "evidence_ids": []string{change}})
	if result, err := run.statusTool().Call(ctx, input, nil); err != nil || !result.IsError {
		t.Fatal("status alone sealed completion", err)
	}
	var note string
	for i := range 8 {
		_, note = r.observe(ctx, "read_file", nil, fmt.Sprint(i), false)
	}
	state, err := mem.Snapshot()
	if err != nil || len(state.Entries) != 0 || len(state.Observations) != 11 || !strings.Contains(note, "阶段复核") {
		t.Fatal("review should prompt without introducing a hypothesis", err)
	}
}

func TestLargeJournalSecretChecks(t *testing.T) {
	padding := strings.Repeat("inventory row\n", 4000)
	for _, value := range []string{"Authorization: fixture", "COOKIE: fixture", "API_KEY=fixture", "paſſword: fixture", "pwd=fixture", "Secret=fixture", "token=fixture", "Bearer abcdefgh", "Basic abcdefgh", "eyJabcdefgh.abcdefgh.abcdefgh", "ghp_abcdefghijkl", "https://test:fixture@localhost", "-----BEGIN PRIVATE KEY-----fixture-----END PRIVATE KEY-----", "密钥：fixture"} {
		if !researchContainsSecret(value) || !researchContainsSecret(padding+value) {
			t.Fatalf("missed fixture %q", value)
		}
	}
	if researchContainsSecret(padding) {
		t.Fatal("incorrect rejection")
	}
}
