package runtime

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestModelUsageLogAndSessionTokenDetails(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	p, err := project.Create(cfg.Root, "token-details", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	r, err := OpenPaused(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	s, err := p.Session(p.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	modelCfg := agent.ConfigFrom("openai", "fixture", "http://fixture.invalid/v1", "fixture-key", "")
	modelCfg.ContextWindowK = 256
	observer := r.tokenObserver(s, modelCfg, 77)
	observer.Started()
	observer.Usage(llm.Usage{InputTokens: 100, OutputTokens: 10, CacheReadTokens: 70, CacheWriteTokens: 5})
	observer.Usage(llm.Usage{InputTokens: 50, OutputTokens: 5, CacheReadTokens: 20})
	observer.Finished(agent.ModelRequestResult{
		Usage:  llm.Usage{InputTokens: 150, OutputTokens: 15, CacheReadTokens: 90, CacheWriteTokens: 5},
		Status: "completed",
	})

	usage, err := r.TokenUsage()
	if err != nil {
		t.Fatal(err)
	}
	got := usage[s.ID]
	if got.Role != "main" || got.Total != 165 || got.Input != 150 || got.Output != 15 || got.CacheRead != 90 || got.CacheWrite != 5 ||
		got.Requests != 1 || got.LastInput != 150 || got.LastOutput != 15 || got.LastCacheRead != 90 ||
		got.Context != 165 || got.LastStatus != "completed" || got.Adapter != "openai" {
		t.Fatalf("token details=%+v", got)
	}
	turn, err := p.DB.Exec(`INSERT INTO turns(session_id,message,status,queued_ms,started_ms,finished_ms,request_key)
 VALUES(?,?,'completed',1,1,2,'summary-test')`, s.ID, "summary")
	if err != nil {
		t.Fatal(err)
	}
	turnID, err := turn.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []struct{ name, status string }{
		{"bash", "completed"}, {"bash", "failed"}, {"web_search", "completed"}, {"read_file", "interrupted"},
	} {
		if _, err := p.DB.Exec("INSERT INTO tool_activity(turn_id,name,status,started_ms,ended_ms) VALUES(?,?,?,1,2)",
			turnID, tool.name, tool.status); err != nil {
			t.Fatal(err)
		}
	}
	summary, err := r.ProjectSummary(usage)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Sessions != 1 || summary.Total != 165 || summary.Input != 150 || summary.Output != 15 ||
		summary.CacheRead != 90 || summary.CacheWrite != 5 || summary.Requests != 1 {
		t.Fatalf("project summary tokens=%+v", summary)
	}
	if len(summary.Roles) != 1 || summary.Roles[0].Role != "main" || summary.Roles[0].Sessions != 1 ||
		summary.Roles[0].Requests != 1 || summary.Roles[0].Input != 150 || summary.Roles[0].Output != 15 ||
		summary.Roles[0].CacheRead != 90 || summary.Roles[0].Tools != 4 {
		t.Fatalf("project role summary=%+v", summary.Roles)
	}
	if summary.Tools.Calls != 4 || summary.Tools.Completed != 2 || summary.Tools.Failed != 1 ||
		summary.Tools.Interrupted != 1 || summary.Tools.Running != 0 || len(summary.Tools.Top) != 3 {
		t.Fatalf("project tool summary=%+v", summary.Tools)
	}
	if top := summary.Tools.Top[0]; top.Name != "bash" || top.Calls != 2 || top.Completed != 1 || top.Failed != 1 {
		t.Fatalf("top tool=%+v", top)
	}
	path := filepath.Join(p.Dir, "logs", "model_usage.jsonl")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	if !scanner.Scan() {
		t.Fatal("missing model_usage.jsonl record")
	}
	var record ModelUsageRecord
	if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record.Session != s.ID || record.Role != "main" || record.Turn != 77 || record.Request != 1 ||
		record.InputTokens != 150 || record.OutputTokens != 15 || record.CacheReadTokens != 90 ||
		record.CacheWriteTokens != 5 || record.CacheMissTokens != 60 || record.Status != "completed" ||
		record.DurationMS < 0 || record.Model != "fixture" || record.Adapter != "openai" {
		t.Fatalf("usage record=%+v", record)
	}
}
