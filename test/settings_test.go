package test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/settings"
)

func TestSolverConcurrencySettings(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "config", "settings.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Limits.Solvers != 4 || !strings.Contains(string(data), "solvers_per_challenge") || strings.Contains(string(data), "calls_per_challenge") {
		t.Fatalf("unexpected new settings: %s", data)
	}
	for _, tc := range []struct {
		line string
		want int
	}{
		{"calls_per_challenge = 1", 4},
		{"solvers_per_challenge = 1", 1},
		{"solvers_per_challenge = 4", 4},
		{"solvers_per_challenge = 0", 0},
		{"solvers_per_challenge = 5", 0},
		{"solver_per_challenge = 2", 0},
	} {
		if err := os.WriteFile(path, []byte("parallel_sessions = 7\n"+tc.line+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := settings.Load(root)
		if tc.want == 0 {
			if err == nil {
				t.Errorf("accepted %q", tc.line)
			}
		} else if err != nil || cfg.Limits.Parallel != 7 || cfg.Limits.Solvers != tc.want {
			t.Errorf("%q: got %+v, err=%v", tc.line, cfg.Limits, err)
		}
	}
}

func TestModelCallCountWithoutQuota(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", streaming), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if streaming {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"}}]}`+"\n\n")
					fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"completion_tokens":1}}`+"\n\ndata: [DONE]\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"completion_tokens":1}}`)
			}))
			defer srv.Close()
			cfg := agent.ConfigFrom("openai", "fixture", srv.URL+"/v1", "local", "")
			cfg.Stream = streaming
			var count atomic.Int32
			ctx := agent.WithModelObserver(t.Context(), &agent.ModelObserver{Started: func() { count.Add(1) }})
			req := agent.LocalTurn{Role: "main", ID: "main-check", WorkDir: t.TempDir(), TranscriptDir: t.TempDir(), Prompt: "fixture", Message: "ping", MaxTurns: 2}
			for range 2 {
				got, err := agent.RunLocal(ctx, cfg, req)
				if err != nil || got != "ok" {
					t.Fatalf("got %q, err=%v", got, err)
				}
			}
			if count.Load() != 2 {
				t.Fatalf("expected one count per request, got %d", count.Load())
			}
		})
	}
}
