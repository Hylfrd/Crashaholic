package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/compaction"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

func TestMicroToolResults(t *testing.T) {
	for _, name := range []string{"read_file", "list_files", "bash"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			store := transcript.NewStore(dir)
			id := "solver-archive"
			w := store.NewWriter(id, "")
			cfg := compaction.Config{ContextWindow: 128000}
			c := newToolCompactor(cfg, nil, store, id)
			var messages []llm.Message
			add := func(i int, save bool) {
				call := fmt.Sprintf("call-%d", i)
				pair := []llm.Message{
					{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, Name: name, ID: call, Input: json.RawMessage("{}")}}},
					{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText(call, strings.Repeat(call+"-原始", 100), false)}},
				}
				pair[1].Content[0].Content = append(pair[1].Content[0].Content, llm.TextBlock("evidence "+call))
				messages = append(messages, pair...)
				if save {
					for _, m := range pair {
						w.RecordMessage(m, llm.Usage{})
					}
				}
			}
			for i := 0; i < 10; i++ {
				add(i, true)
			}
			raw, _ := json.Marshal(messages)
			if v := c.Pre(t.Context(), messages, 72000); !reflect.DeepEqual(v, messages) {
				t.Fatal("early gate")
			}
			var metric CompactionMetrics
			wrapped := observedCompactor{Compactor: c, emit: func(e CompactionMetrics) { metric = e }}
			reduced := wrapped.Pre(t.Context(), messages, 72001)
			if metric.Replaced != 5 || metric.RemovedBytes <= metric.MarkerBytes || metric.Applied || metric.Requests != 0 {
				t.Fatalf("unexpected reduction metrics: %+v", metric)
			}
			for i := 0; i < 10; i++ {
				b := reduced[2*i+1].Content[0]
				if !reflect.DeepEqual(reduced[2*i], messages[2*i]) || b.ToolUseID != messages[2*i].Content[0].ID || !reflect.DeepEqual(b.Content[1], messages[2*i+1].Content[0].Content[1]) {
					t.Fatal("lost pairing or evidence", i)
				}
				if strings.HasPrefix(b.Content[0].Text, "[recall_tool_result ") != (i < 5) {
					t.Fatal("wrong result cleared", i)
				}
			}
			after, _ := json.Marshal(messages)
			if !bytes.Equal(raw, after) {
				t.Fatal("input mutated")
			}
			key := c.key(messages[1].Content[0])
			if !strings.Contains(reduced[1].Content[0].Content[0].Text, key) {
				t.Fatal("unusable ref")
			}
			expected := messages[1].Content[0].Content
			messages = reduced
			for i := 10; i < 25; i++ {
				add(i, true)
				messages = c.Pre(t.Context(), messages, 72001)
			}
			call := func(reader *toolCompactor, want bool) {
				t.Helper()
				res, err := reader.reader().Call(t.Context(), json.RawMessage(fmt.Sprintf(`{"ref":"%s"}`, key)), nil)
				if err != nil || want == res.IsError || want && !reflect.DeepEqual(res.Content, expected) {
					t.Fatalf("recall expected success %t, got %v, %v", want, res.IsError, err)
				}
			}
			call(c, true)
			call(newToolCompactor(cfg, nil, store, id), true)
			other := store.NewWriter("solver-other", "")
			other.RecordMessage(llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{{Type: llm.BlockToolResult, ToolUseID: "call-0", Content: expected}}}, llm.Usage{})
			call(newToolCompactor(cfg, nil, store, "solver-other"), false)
			messages = nil
			for i := 25; i < 35; i++ {
				add(i, i != 25)
			}
			messages[3].Content[0].IsError = true
			messages[5].Content[0].Content[0].Text += "changed"
			result := c.Pre(t.Context(), messages, 72001)
			if !reflect.DeepEqual(result[:6], messages[:6]) {
				t.Fatal("unverified output cleared")
			}
			if err := os.Truncate(store.MainPath(id), 0); err != nil {
				t.Fatal(err)
			}
			call(c, false)
			if !reflect.DeepEqual(c.Pre(t.Context(), messages, 72001), messages) {
				t.Fatal("archive gone")
			}
		})
	}
}

func TestMicroToolManager(t *testing.T) {
	store := transcript.NewStore(t.TempDir())
	cfg := compaction.Config{ContextWindow: 128000}
	original := compaction.New(cfg, func(context.Context, []llm.Message) (string, error) { return "summary", nil })
	opts := agentcore.Options{Tools: []tool.CoreTool{tool.Build(tool.Spec{Name: "bash"})}, Compactor: original, Transcript: store, SessionID: "solver-demo"}
	enableToolCompaction(&opts)
	if opts.Compactor != original || len(opts.Tools) != 1 {
		t.Fatal("overrode existing manager")
	}
	opts.Compactor = nil
	opts.Compaction = &cfg
	enableToolCompaction(&opts)
	if _, ok := opts.Compactor.(*toolCompactor); !ok || len(opts.Tools) != 2 || opts.Tools[1].Name() != recallResult || opts.Compaction != nil {
		t.Fatal("host compactor not installed")
	}
}
