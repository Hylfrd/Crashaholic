package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/tool"
)

func TestPublicToolActivitiesDoNotExposePayload(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call-1","type":"function","function":{"name":"ExecuteExtraTool","arguments":%q}}]},"finish_reason":"tool_calls"}]}`, `{"tool_name":"mcp__demo__read","params":{"text":"private-input"}}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"public"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()
	cfg := ConfigFrom("openai", "fixture", srv.URL+"/v1", "fixture-only", "")
	cfg.Stream = false
	mock := tool.Build(tool.Spec{Name: tool.ExecuteExtraToolName, Description: "demo", Schema: map[string]any{"type": "object"}, Run: func(context.Context, json.RawMessage, *tool.ToolContext) (tool.Result, error) {
		return tool.Errorf("private-output"), nil
	}})
	var got []ToolActivity
	var public []string
	turn := LocalTurn{Role: "main", ID: "main-fixture", WorkDir: t.TempDir(), TranscriptDir: t.TempDir(),
		Prompt: tool.RenderDeferredToolsBlock([]string{"mcp__demo__read"}), Tools: []tool.CoreTool{mock}, Message: "demo",
		OnTool: func(a ToolActivity) { got = append(got, a) },
		Emit:   func(_, detail string) { public = append(public, detail) },
	}
	text, err := RunLocal(t.Context(), cfg, turn)
	if err != nil || text != "public" || len(got) != 2 {
		t.Fatalf("%s %v %+v", text, err, got)
	}
	if strings.Contains(strings.Join(public, "\n"), "private-") {
		t.Fatal("sensitive payload leaked into public events")
	}
	if got[0].Name != "mcp__demo__read" || got[0].Status != "running" || got[1].CallID != got[0].CallID || got[1].Name != got[0].Name || got[1].Status != "failed" ||
		!strings.Contains(got[0].Instruction, "private-input") || !strings.Contains(got[1].Result, "private-output") {
		t.Fatal(got)
	}
}
