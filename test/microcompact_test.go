package test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/norma/tool"
)

// A real LocalTurn with a mocked model, including the SDK's transcript recorder
// and compaction boundary. Do not re-run a command to reconstruct its output.
func TestMicroCompactModelRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		profile                string
		window, micro, summary int
	}{
		{"default_256K", 0, 148801, 236000},
		{"explicit_128K", 128, 72001, 108000},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			runMicroCompactRoundTrip(t, tc.window, tc.micro, tc.summary)
		})
	}
}
func runMicroCompactRoundTrip(t *testing.T, window, micro, summary int) {
	const session = "main-compact"
	dir := t.TempDir()
	var mu sync.Mutex
	var step, executed, summaries int
	var key, original string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var req struct {
			Tools    []json.RawMessage
			Messages []struct {
				Role, Content string
				ID            string `json:"tool_call_id"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			http.Error(w, "invalid", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		answer := func(s string) {
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, s)
		}
		if len(req.Tools) == 0 {
			summaries++
			answer("<summary>snapshot</summary>")
			return
		}
		step++
		last := req.Messages[len(req.Messages)-1]
		if step == 2 {
			original = last.Content
		}
		if step == 11 {
			cleared := 0
			for _, m := range req.Messages {
				if m.Role != "tool" {
					continue
				}
				if strings.Contains(m.Content, "[recall_tool_result ref=") {
					cleared++
					if m.ID == "item1" {
						key = strings.TrimSuffix(strings.TrimPrefix(m.Content, "[recall_tool_result ref="), "]")
					}
				}
			}
			if cleared != 5 || len(key) != 32 {
				t.Errorf("cleared %d, ref length %d", cleared, len(key))
			}
		}
		if step == 12 || step == 14 {
			if last.Content != original || last.ID != fmt.Sprintf("item%d", step-1) {
				t.Error("original result not restored")
			}
			answer("done")
			return
		}
		n, input, used := "bash", "{}", 1000
		if step == 10 {
			used = micro
		}
		if step == 11 || step == 13 {
			n = "recall_tool_result"
			input = fmt.Sprintf(`{"ref":%q}`, key)
		}
		if step == 11 {
			used = summary
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"item%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":%d}}`, step, n, input, used)
	}))
	defer server.Close()
	mock := tool.Build(tool.Spec{Name: "bash", Description: "fake output", Schema: map[string]any{"type": "object"}, Run: func(context.Context, json.RawMessage, *tool.ToolContext) (tool.Result, error) {
		executed++
		return tool.Text(fmt.Sprintf("original-%d ", executed) + strings.Repeat("abc", 300)), nil
	}})
	cfg := agent.ConfigFrom("openai", "fixture", server.URL+"/v1", "test", "")
	cfg.Stream = false
	cfg.ContextWindowK = window
	turn := agent.LocalTurn{ID: session, Role: "main", TranscriptDir: dir, WorkDir: filepath.Join(dir, "work"), Prompt: "fixture", Message: "local sample", Tools: []tool.CoreTool{mock}, MaxTurns: 16}
	for i := 0; i < 2; i++ {
		_, err := agent.RunLocal(t.Context(), cfg, turn)
		check(t, err)
	}
	mu.Lock()
	defer mu.Unlock()
	raw, err := os.ReadFile(filepath.Join(dir, session+".jsonl"))
	check(t, err)
	if executed != 10 || summaries != 1 || step != 14 || original == "" || !strings.Contains(string(raw), original) {
		t.Fatalf("commands=%d summaries=%d requests=%d transcript=%t", executed, summaries, step, strings.Contains(string(raw), original))
	}
}
