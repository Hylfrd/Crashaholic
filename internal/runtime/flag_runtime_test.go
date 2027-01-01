package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestSubmissionProgressSharedAcrossModes(t *testing.T) {
	for _, mode := range []string{"manual", "auto"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			cfg, err := settings.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			p, err := project.Create(root, "progress-"+mode, mode)
			if err != nil {
				t.Fatal(err)
			}
			challenge, _, err := p.Import(project.Input{Name: "multi", Source: "fixture", Description: "two flags"})
			if err != nil {
				t.Fatal(err)
			}
			session, err := p.NewSession(challenge.ID, "", "solver")
			if err != nil {
				t.Fatal(err)
			}
			runtime, err := Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
				return "", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { runtime.Close(); _ = p.Close() }()

			first, _, err := p.ReportFlag(session.ID, "flag{one}")
			if err != nil {
				t.Fatal(err)
			}
			if err = p.SetFlagStatus(first.ID, "ACCEPTED", "accepted"); err != nil {
				t.Fatal(err)
			}
			if err = runtime.applySubmissionProgress(first, "ACCEPTED", map[string]any{
				"flag_count": float64(2), "correct_flag_count": float64(1), "is_completed": false,
			}); err != nil {
				t.Fatal(err)
			}
			if complete, err := runtime.challengeComplete(challenge.ID); err != nil || complete {
				t.Fatalf("partial flag complete=%v err=%v", complete, err)
			}
			control, err := runtime.control(challenge.ID)
			if err != nil || control.Reason == "complete" {
				t.Fatalf("partial control=%+v err=%v", control, err)
			}

			second, _, err := p.ReportFlag(session.ID, "flag{two}")
			if err != nil {
				t.Fatal(err)
			}
			if err = p.SetFlagStatus(second.ID, "ACCEPTED", "accepted"); err != nil {
				t.Fatal(err)
			}
			if err = runtime.applySubmissionProgress(second, "ACCEPTED", map[string]any{
				"flag_count": float64(2), "correct_flag_count": float64(2), "is_completed": true,
			}); err != nil {
				t.Fatal(err)
			}
			control, err = runtime.control(challenge.ID)
			if err != nil || control.Reason != "complete" || control.Verdict != "ACCEPTED" {
				t.Fatalf("final control=%+v err=%v", control, err)
			}
		})
	}
}

func TestAutoMainNoLongerOwnsProgressOrHintLedgerTools(t *testing.T) {
	r, _ := openCollabRuntime(t, "auto")
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	session, _ := openCollabRuntime(t, "manual")
	manualMain, err := session.P.Session(session.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.P.DB.Exec("UPDATE options SET server='fixture' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	has := func(tools []string, name string) bool {
		for _, candidate := range tools {
			if candidate == name {
				return true
			}
		}
		return false
	}
	names := func(runtime *Engine, s project.Session) []string {
		var out []string
		for _, available := range runtime.tools(s) {
			out = append(out, available.Name())
		}
		return out
	}
	autoTools := names(r, main)
	for _, retired := range []string{"record_auto_progress", "set_auto_hint_limit", "auto_hint_status", "record_auto_hint"} {
		if has(autoTools, retired) {
			t.Fatalf("retired Auto-only tool %q is still exposed", retired)
		}
	}
	if !has(autoTools, "redeem_hint") || !has(autoTools, "submit_flag") {
		t.Fatalf("Auto Main runtime capabilities=%v", autoTools)
	}
	if has(names(session, manualMain), "redeem_hint") {
		t.Fatal("Manual project exposed autonomous Hint redemption")
	}
}

func TestRedeemHintUsesRuntimeBindingAndEnforcesLimit(t *testing.T) {
	var hintCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var message struct {
			ID     *int64         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.NewDecoder(req.Body).Decode(&message) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if message.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := any(map[string]any{"protocolVersion": "2025-06-18"})
		if message.Method == "tools/list" {
			result = map[string]any{"tools": []any{map[string]any{
				"name": "get_hint", "description": "Redeem one paid hint",
				"inputSchema": map[string]any{
					"type": "object", "additionalProperties": false,
					"properties": map[string]any{"challenge_id": map[string]any{"type": "string"}},
					"required":   []any{"challenge_id"},
				},
			}}}
		}
		if message.Method == "tools/call" {
			hintCalls.Add(1)
			result = map[string]any{
				"structuredContent": map[string]any{"hint": "use base32", "cost": 5},
				"content":           []any{map[string]any{"type": "text", "text": `{"hint":"use base32","cost":5}`}},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": *message.ID, "result": result})
	}))
	defer server.Close()

	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["fixture"] = contest.Config{URL: server.URL}
	p, err := project.Create(cfg.Root, "hint", "auto")
	if err != nil {
		t.Fatal(err)
	}
	challenge, _, err := p.Import(project.Input{Name: "hint", Source: "fixture", ExternalID: "ext-1", Description: "hint"})
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { runtime.Close(); _ = p.Close() }()
	if _, err = p.DB.Exec("UPDATE options SET server='fixture',paused=0,manual_start=1 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	discovery, err := runtime.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.bindHint("fixture", discovery, args{"method": "get_hint", "challenge_path": "/challenge_id"}); err != nil {
		t.Fatal(err)
	}
	if err = p.SetHintLimit(challenge.ID, challenge.Version, 1); err != nil {
		t.Fatal(err)
	}
	got, err := runtime.RedeemHint(context.Background(), challenge.ID, "cost is not yet known")
	if err != nil {
		t.Fatal(err)
	}
	if got.(map[string]any)["status"] != "COST_UNKNOWN" || hintCalls.Load() != 0 {
		t.Fatalf("unknown cost unexpectedly redeemed: %+v calls=%d", got, hintCalls.Load())
	}
	if _, err = runtime.bindHint("fixture", discovery, args{
		"method": "get_hint", "challenge_path": "/challenge_id",
		"cost_type": "none", "cost_value": "0", "cost_scope": "none",
	}); err != nil {
		t.Fatal(err)
	}
	got, err = runtime.RedeemHint(context.Background(), challenge.ID, "resolve the remaining encoding ambiguity")
	if err != nil {
		t.Fatal(err)
	}
	result := got.(map[string]any)
	if result["status"] != "REDEEMED" || !strings.Contains(fmt.Sprint(result["hint"]), "use base32") {
		t.Fatalf("redeem result=%+v", result)
	}
	if hintCalls.Load() != 1 {
		t.Fatalf("hint calls=%d", hintCalls.Load())
	}
	limit, used, err := p.HintStatus(challenge.ID, challenge.Version)
	if err != nil || limit != 1 || used != 1 {
		t.Fatalf("hint status=%d/%d err=%v", used, limit, err)
	}
	records, err := p.HintRecords(challenge.ID, challenge.Version)
	if err != nil || len(records) != 1 || !strings.Contains(records[0].Decision, "hint_cost") || !strings.Contains(records[0].Decision, "alternatives") {
		t.Fatalf("decision snapshot missing: records=%+v err=%v", records, err)
	}
	board, err := runtime.HintBoard(challenge.ID)
	if err != nil || board["hint_cost"] == nil || board["alternatives"] == nil {
		t.Fatalf("hint board=%+v err=%v", board, err)
	}
	got, err = runtime.RedeemHint(context.Background(), challenge.ID, "second call must not spend again")
	if err != nil {
		t.Fatal(err)
	}
	if got.(map[string]any)["status"] != "LIMIT_REACHED" || hintCalls.Load() != 1 {
		t.Fatalf("limited redeem=%+v calls=%d", got, hintCalls.Load())
	}
}

func TestPlatformResponseProgressIsIngestedWithoutMainLedgerTool(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(root, "observed-progress", "manual")
	if err != nil {
		t.Fatal(err)
	}
	challenge, _, err := p.Import(project.Input{Name: "observed", Source: "fixture", ExternalID: "ext-7", Description: "progress"})
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { runtime.Close(); _ = p.Close() }()
	runtime.ingestPlatformProgress("fixture", map[string]any{"data": []any{map[string]any{
		"unique_code": "ext-7", "progress": map[string]any{
			"flag_count": float64(3), "correct_flag_count": float64(1), "is_completed": false,
		},
	}}})
	progress, err := p.FlagProgress(challenge.ID, challenge.Version)
	if err != nil || progress.FlagCount != 3 || progress.CorrectFlagCount != 1 || progress.IsCompleted {
		t.Fatalf("observed progress=%+v err=%v", progress, err)
	}
}

func TestSubmitFlagUpdatesMultiFlagProgressInBothModes(t *testing.T) {
	for _, mode := range []string{"manual", "auto"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var message struct {
					ID     *int64         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.NewDecoder(req.Body).Decode(&message) != nil {
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				if message.ID == nil {
					w.WriteHeader(http.StatusAccepted)
					return
				}
				result := any(map[string]any{"protocolVersion": "2025-06-18"})
				if message.Method == "tools/list" {
					result = map[string]any{"tools": []any{map[string]any{
						"name": "contest_submit", "description": "submit a flag",
						"inputSchema": map[string]any{
							"type": "object", "additionalProperties": false,
							"properties": map[string]any{
								"challenge": map[string]any{"type": "string"},
								"flag":      map[string]any{"type": "string"},
							},
							"required": []any{"challenge", "flag"},
						},
					}}}
				}
				if message.Method == "tools/call" {
					n := calls.Add(1)
					data := map[string]any{
						"accepted": true, "flag_count": 2, "correct_flag_count": n,
						"is_completed": n >= 2,
					}
					result = map[string]any{
						"structuredContent": data,
						"content":           []any{map[string]any{"type": "text", "text": marshal(data)}},
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": *message.ID, "result": result})
			}))
			defer server.Close()

			cfg, err := settings.Load(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg.Servers["fixture"] = contest.Config{URL: server.URL}
			p, err := project.Create(cfg.Root, "submit-"+mode, mode)
			if err != nil {
				t.Fatal(err)
			}
			challenge, _, err := p.Import(project.Input{Name: "submit", Source: "fixture", ExternalID: "ext-submit", Description: "two flags"})
			if err != nil {
				t.Fatal(err)
			}
			runtime, err := Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
				return "", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { runtime.Close(); _ = p.Close() }()
			if _, err = p.DB.Exec("UPDATE options SET server='fixture',paused=0,manual_start=1 WHERE id=1"); err != nil {
				t.Fatal(err)
			}
			if _, err = p.DB.Exec(`INSERT INTO submission_bindings
 (server,method,flag_path,challenge_path,constants,verdict_path,accepted_values,rejected_values,updated_ms)
 VALUES('fixture','contest_submit','/flag','/challenge','{}','/accepted','["true"]','["false"]',1)`); err != nil {
				t.Fatal(err)
			}
			solver, err := p.NewSession(challenge.ID, "", "solver")
			if err != nil {
				t.Fatal(err)
			}
			first, _, err := p.ReportFlag(solver.ID, "flag{one}")
			if err != nil {
				t.Fatal(err)
			}
			second, _, err := p.ReportFlag(solver.ID, "flag{two}")
			if err != nil {
				t.Fatal(err)
			}
			got, err := runtime.submitFlag(context.Background(), solver, args{"flag_id": first.ID})
			if err != nil {
				t.Fatal(err)
			}
			firstResult := got.(map[string]any)
			if firstResult["status"] != "ACCEPTED" || firstResult["challenge_completed"] != false {
				t.Fatalf("first submit=%+v", firstResult)
			}
			got, err = runtime.submitFlag(context.Background(), solver, args{"flag_id": second.ID})
			if err != nil {
				t.Fatal(err)
			}
			secondResult := got.(map[string]any)
			if secondResult["status"] != "ACCEPTED" || secondResult["challenge_completed"] != true {
				t.Fatalf("second submit=%+v", secondResult)
			}
			progress, err := p.FlagProgress(challenge.ID, challenge.Version)
			if err != nil || progress.CorrectFlagCount != 2 || !progress.IsCompleted {
				t.Fatalf("progress=%+v err=%v", progress, err)
			}
		})
	}
}
