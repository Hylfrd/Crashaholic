package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

type submissionEnvironmentFixture struct {
	runtime       *Engine
	project       *project.Project
	challenge     project.Challenge
	solver        project.Session
	flag          project.Flag
	calls         atomic.Int32
	accept        atomic.Bool
	expireOnCall  atomic.Bool
	submissionURL string
}

func newSubmissionEnvironmentFixture(t *testing.T, accept bool) *submissionEnvironmentFixture {
	t.Helper()
	var fixture *submissionEnvironmentFixture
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
			fixture.calls.Add(1)
			if fixture.expireOnCall.Swap(false) {
				now := time.Now().UnixMilli()
				if _, err := fixture.project.DB.Exec(`UPDATE challenge_environment
 SET state='queued',lease_id='',updated_ms=? WHERE challenge_id=? AND version=?`,
					now, fixture.challenge.ID, fixture.challenge.Version); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				if _, err := fixture.project.DB.Exec(`UPDATE environment_leases
 SET state='released',released_ms=? WHERE challenge_id=? AND version=? AND state='active'`,
					now, fixture.challenge.ID, fixture.challenge.Version); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			data := map[string]any{"correct": fixture.accept.Load()}
			result = map[string]any{
				"structuredContent": data,
				"content":           []any{map[string]any{"type": "text", "text": marshal(data)}},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": *message.ID, "result": result})
	}))
	t.Cleanup(server.Close)

	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["fixture"] = contest.Config{URL: server.URL}
	p, err := project.Create(cfg.Root, "submission-environment", "auto")
	if err != nil {
		t.Fatal(err)
	}
	challenge, _, err := p.Import(project.Input{Name: "submission-environment", Source: "fixture", ExternalID: "ext-submit", Description: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Close(); _ = p.Close() })
	if _, err := p.DB.Exec("UPDATE options SET server='fixture',paused=0,manual_start=1 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`INSERT INTO submission_bindings
 (server,method,flag_path,challenge_path,constants,verdict_path,accepted_values,rejected_values,updated_ms)
 VALUES('fixture','contest_submit','/flag','/challenge','{}','/correct','["true"]','["false"]',1)`); err != nil {
		t.Fatal(err)
	}
	solver, err := p.NewSession(challenge.ID, "", "solver")
	if err != nil {
		t.Fatal(err)
	}
	flag, _, err := p.ReportFlag(solver.ID, "flag{environment-fixture}")
	if err != nil {
		t.Fatal(err)
	}
	fixture = &submissionEnvironmentFixture{
		runtime: rt, project: p, challenge: challenge, solver: solver, flag: flag,
		submissionURL: server.URL,
	}
	fixture.accept.Store(accept)
	return fixture
}

func setSubmissionEnvironment(t *testing.T, p *project.Project, challenge project.Challenge, ready bool) {
	t.Helper()
	now := time.Now().UnixMilli()
	state, leaseID := "queued", ""
	if ready {
		state, leaseID = "ready", "lease-submit"
	}
	if _, err := p.DB.Exec(`INSERT INTO challenge_environment
 (challenge_id,version,expected,state,lease_id,updated_ms) VALUES(?,?,1,?,?,?)
 ON CONFLICT(challenge_id,version) DO UPDATE SET expected=1,state=excluded.state,lease_id=excluded.lease_id,updated_ms=excluded.updated_ms`,
		challenge.ID, challenge.Version, state, leaseID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`DELETE FROM environment_leases WHERE challenge_id=? AND version=?`, challenge.ID, challenge.Version); err != nil {
		t.Fatal(err)
	}
	if ready {
		if _, err := p.DB.Exec(`INSERT INTO environment_leases
 (id,challenge_id,version,lease_until_ms,created_ms,state) VALUES('lease-submit',?,?,0,?,'active')`,
			challenge.ID, challenge.Version, now); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAutoSubmissionRequiresRunningEnvironmentAndRetriesSameFlag(t *testing.T) {
	fixture := newSubmissionEnvironmentFixture(t, true)
	setSubmissionEnvironment(t, fixture.project, fixture.challenge, false)

	got, err := fixture.runtime.submitFlag(context.Background(), fixture.solver, args{"flag_id": fixture.flag.ID})
	if err != nil {
		t.Fatal(err)
	}
	first := got.(map[string]any)
	if first["status"] != "ENVIRONMENT_REQUIRED" || first["submitted"] != false {
		t.Fatalf("inactive environment result=%+v", first)
	}
	if calls := fixture.calls.Load(); calls != 0 {
		t.Fatalf("inactive environment reached platform %d times", calls)
	}

	setSubmissionEnvironment(t, fixture.project, fixture.challenge, true)
	got, err = fixture.runtime.submitFlag(context.Background(), fixture.solver, args{"flag_id": fixture.flag.ID})
	if err != nil {
		t.Fatal(err)
	}
	second := got.(map[string]any)
	if second["status"] != "ACCEPTED" || second["cached"] != false || second["duplicate"] != false {
		t.Fatalf("retried same flag=%+v", second)
	}
	if calls := fixture.calls.Load(); calls != 1 {
		t.Fatalf("platform calls=%d, want 1", calls)
	}
}

func TestAutoSubmissionRejectionDuringEnvironmentLossIsRetryable(t *testing.T) {
	fixture := newSubmissionEnvironmentFixture(t, false)
	setSubmissionEnvironment(t, fixture.project, fixture.challenge, true)
	fixture.expireOnCall.Store(true)

	got, err := fixture.runtime.submitFlag(context.Background(), fixture.solver, args{"flag_id": fixture.flag.ID})
	if err != nil {
		t.Fatal(err)
	}
	first := got.(map[string]any)
	if first["status"] != flagStatusRetryable || first["retryable"] != true || first["reason"] != "environment_inactive" {
		t.Fatalf("environment-loss rejection=%+v", first)
	}
	var status, receipt string
	if err := fixture.project.DB.QueryRow(`SELECT status,receipt FROM flags WHERE id=?`, fixture.flag.ID).Scan(&status, &receipt); err != nil {
		t.Fatal(err)
	}
	if status != flagStatusRetryable || !strings.Contains(receipt, `"status":"retryable"`) ||
		!strings.Contains(receipt, "environment-gate") || !strings.Contains(receipt, "恢复运行环境") {
		t.Fatalf("stored status=%q receipt=%s", status, receipt)
	}

	setSubmissionEnvironment(t, fixture.project, fixture.challenge, true)
	fixture.accept.Store(true)
	got, err = fixture.runtime.submitFlag(context.Background(), fixture.solver, args{"flag_id": fixture.flag.ID})
	if err != nil {
		t.Fatal(err)
	}
	second := got.(map[string]any)
	if second["status"] != "ACCEPTED" || second["cached"] != false || second["duplicate"] != false {
		t.Fatalf("retry after environment recovery=%+v", second)
	}
	if calls := fixture.calls.Load(); calls != 2 {
		t.Fatalf("platform calls=%d, want 2", calls)
	}
}

func TestAutoSubmissionRejectedWithRunningEnvironmentIsTerminalAndNotDuplicate(t *testing.T) {
	fixture := newSubmissionEnvironmentFixture(t, false)
	setSubmissionEnvironment(t, fixture.project, fixture.challenge, true)

	got, err := fixture.runtime.submitFlag(context.Background(), fixture.solver, args{"flag_id": fixture.flag.ID})
	if err != nil {
		t.Fatal(err)
	}
	first := got.(map[string]any)
	if first["status"] != "REJECTED" || first["duplicate"] != false || first["cached"] != false {
		t.Fatalf("running-environment rejection=%+v", first)
	}

	got, err = fixture.runtime.submitFlag(context.Background(), fixture.solver, args{"flag_id": fixture.flag.ID})
	if err != nil {
		t.Fatal(err)
	}
	second := got.(map[string]any)
	if second["status"] != "REJECTED" || second["cached"] != true || second["duplicate"] != false {
		t.Fatalf("cached rejection=%+v", second)
	}
	if calls := fixture.calls.Load(); calls != 1 {
		t.Fatalf("cached rejection resent platform call: %d", calls)
	}
}
