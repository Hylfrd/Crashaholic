package runtime

import (
	"encoding/json"
	"fmt"
	"github.com/Autumn-27/norma/llm"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestModelMetricsRoundTrip(t *testing.T) {
	p, err := project.Create(t.TempDir(), "usage", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	s, err := p.Session(p.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{P: p}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(q.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":150,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":120}}}`+"\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":2,"prompt_cache_hit_tokens":75,"prompt_cache_miss_tokens":25}}`)
	}))
	defer srv.Close()
	cfg := agent.ConfigFrom("openai", "fixture", srv.URL, "fixture-key", "")

	for i := 0; i < 2; i++ {
		if err := initTokenUsage(p.DB); err != nil {
			t.Fatal(err)
		}
		ctx := agent.WithModelObserver(t.Context(), r.tokenObserver(s, cfg, int64(i+1)))
		cfg.Stream = i > 0
		out, err := agent.RunLocal(ctx, cfg, agent.LocalTurn{ID: s.ID, Role: s.Role, WorkDir: s.WorkDir, TranscriptDir: s.TranscriptDir, Prompt: "private system", Message: "private user"})
		if err != nil || out != "ok" {
			t.Fatal(err, out)
		}
	}
	var n int
	check := func(q string, want int) {
		t.Helper()
		if err := p.DB.QueryRow(q).Scan(&n); err != nil || n != want {
			t.Fatalf("query %s got %d want %d: %v", q, n, want, err)
		}
	}
	check("SELECT count(*) FROM model_requests", 2)
	check("SELECT count(*) FROM model_requests WHERE sample_no=1 AND cache_read_tokens=75 AND cache_miss_tokens=25 AND first_delta_ms IS NULL", 1)
	check("SELECT count(*) FROM model_requests WHERE sample_no=2 AND first_change='append' AND cache_miss_tokens=30 AND first_delta_ms IS NOT NULL AND output_text_bytes=2 AND duplicate_bytes=12", 1)
	check("SELECT count(*) FROM model_context_lifetimes WHERE kind='message' AND appearances=3 AND cumulative_bytes=36", 1)
	check("SELECT count(*) FROM model_context_spans WHERE digest LIKE '%private%' OR ref LIKE '%private%'", 0)
	check("SELECT total FROM session_tokens", 254)

	obs := r.tokenObserver(s, cfg, 3)
	obs.Started()
	obs.Finished(agent.ModelRequestResult{Details: &agent.RequestMetrics{Started: time.Now(), SummaryID: "s1", StopReason: "max_tokens"}, Status: "completed",
		Usage: llm.Usage{InputTokens: 120, OutputTokens: 40}})
	obs.Compacted(agent.CompactionMetrics{ID: "s1", Trigger: "auto", Started: time.Now(), Applied: true, Replaced: 1, Requests: 1, PreTokens: 120})
	obs.Started()
	obs.Finished(agent.ModelRequestResult{Details: &agent.RequestMetrics{Started: time.Now(), Blocks: []agent.ContextBlock{{Kind: "system", Digest: "other", Bytes: 5}}}, Status: "completed", Usage: llm.Usage{InputTokens: 5}})
	check("SELECT count(*) FROM model_requests WHERE compaction_id='s1' AND cache_miss_tokens IS NULL", 2)
	check("SELECT count(*) FROM model_requests WHERE kind='summary' AND sample_no IS NULL AND stop_reason='max_tokens'", 1)
	check("SELECT count(*) FROM model_compactions WHERE applied AND replaced_results=1 AND summary_bytes=0", 1)
	check("SELECT count(*) FROM model_requests WHERE first_change='system' AND sample_no=3 AND prefix_bytes=0", 1)
	check("SELECT count(*) FROM model_context_spans WHERE last_sample IS NULL", 1)
	check("SELECT count(*) FROM model_usage_totals WHERE kind='normal' AND requests=3 AND cache_samples=2 AND unclassified_input_tokens=5 AND cache_miss_tokens=55 AND cache_hit_rate=0.78", 1)
	check("SELECT SUM(cumulative_bytes)=(SELECT SUM(context_bytes) FROM model_requests WHERE sample_no IS NOT NULL) FROM model_context_lifetimes", 1)
}

func TestCacheReporting(t *testing.T) {
	zero, n := 0, 15
	r := ModelUsageRecord{InputTokens: 25}
	_, miss, src := cacheAccounting(r, agent.WireUsage{Hit: &zero})
	if src == "unknown" || miss == nil || *miss != 25 {
		t.Fatal("explicit zero lost")
	}
	read, miss, src := cacheAccounting(r, agent.WireUsage{Miss: &n})
	if read == nil || miss == nil || *read != 10 || *miss != 15 {
		t.Fatal("miss fallback", src)
	}
	read, miss, src = cacheAccounting(r, agent.WireUsage{Cached: &zero, Hit: &n})
	if src != "conflict" || read != nil || miss != nil {
		t.Fatal("conflicting aliases should be flagged")
	}
}
