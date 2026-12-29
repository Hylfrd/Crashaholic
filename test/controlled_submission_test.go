package test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	rt "github.com/Hylfrd/Crashaholic/internal/runtime"
)

func call(t *testing.T, v agent.LocalTurn, name string, params any, fail bool) string {
	t.Helper()
	b, err := json.Marshal(params)
	check(t, err)
	for _, tool := range v.Tools {
		if tool.Name() == name {
			got, err := tool.Call(t.Context(), b, nil)
			check(t, err)
			if got.IsError != fail {
				t.Fatalf("%s: %s", name, got.Flatten())
			}
			return got.Flatten()
		}
	}
	t.Fatalf("missing %s", name)
	return ""
}

type heldTurn struct {
	turn agent.LocalTurn
	done chan struct{}
}

func TestControlledSubmissionAndCrossTurnObservation(t *testing.T) {
	var answerCalls atomic.Int32
	var initializeCalls, listCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var message struct {
			ID     int
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
			t.Errorf("bad MCP request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		result := ""
		switch message.Method {
		case "initialize":
			initializeCalls.Add(1)
			result = `{"protocolVersion":"2025-06-18"}`
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			return
		case "tools/list":
			listCalls.Add(1)
			result = `{"tools":[
			 {"name":"inventory.read","description":"Read inventory","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{}}},
			 {"name":"answer.send","description":"Send one proposed answer for judging","inputSchema":{"type":"object","required":["solution","target","confirmation"],"properties":{"solution":{"type":"string"},"target":{"type":"string"},"confirmation":{"type":"boolean"}}}}
			]}`
		case "tools/call":
			if message.Params.Name != "answer.send" {
				t.Errorf("unexpected tool %s", message.Params.Name)
				return
			}
			answerCalls.Add(1)
			solution, _ := message.Params.Arguments["solution"].(string)
			target, _ := message.Params.Arguments["target"].(string)
			confirmation, _ := message.Params.Arguments["confirmation"].(bool)
			if !confirmation {
				t.Error("bound constant was not sent")
			}
			if solution == "good-flag" && target == "18" {
				result = `{"structuredContent":{"correct":true,"message":"accepted by fixture"}}`
			} else if solution == "raw-flag" && target == "17" {
				result = `{"structuredContent":{"correct":true,"message":"accepted by fixture"}}`
			} else if solution == "bad-flag" && target == "19" {
				result = `{"structuredContent":{"correct":false,"message":"rejected by fixture"}}`
			} else if solution == "ambiguous-flag" && target == "20" {
				result = `{"structuredContent":{"pending":true,"message":"judging queued"}}`
			} else {
				result = `{"structuredContent":{"correct":false,"message":"rejected by fixture"}}`
			}
		default:
			t.Errorf("unexpected method %s", message.Method)
			return
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, message.ID, result)
	}))
	defer srv.Close()

	cfg := fixtureConfig(t)
	cfg.Servers["fixture"] = contest.Config{URL: srv.URL}
	p, err := project.Create(cfg.Root, "controlled-submit", "manual")
	check(t, err)
	defer p.Close()
	held := make(chan heldTurn, 8)
	r, err := rt.Open(t.Context(), p, cfg, func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		if turn.Role != "main" && turn.Role != "solver" {
			return "ok", nil
		}
		h := heldTurn{turn: turn, done: make(chan struct{})}
		held <- h
		select {
		case <-h.done:
			return "ok", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	check(t, err)
	defer r.Close()
	check(t, r.Configure("fixture", "", "", nil))
	check(t, r.PauseFromUI(false))
	// The background event stream probes the server once and records that
	// this fixture has no sync_events capability. Wait for that probe to
	// settle so its one-time MCP handshake is not mistaken for a submission
	// session reinitialization.
	probeDeadline := time.Now().Add(3 * time.Second)
	for {
		var syncError string
		_ = p.DB.QueryRow("SELECT last_error FROM platform_sync WHERE server='fixture'").Scan(&syncError)
		if strings.Contains(syncError, "sync_events") {
			break
		}
		if time.Now().After(probeDeadline) {
			t.Fatal("background event stream probe did not settle")
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitHeld := func(role string) heldTurn {
		t.Helper()
		select {
		case h := <-held:
			if h.turn.Role != role {
				t.Fatalf("got %s, want %s", h.turn.Role, role)
			}
			return h
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s turn", role)
			return heldTurn{}
		}
	}
	callTurn := func(v agent.LocalTurn, name string, input any) string {
		t.Helper()
		return call(t, v, name, input, false)
	}

	first, _, err := r.Import(project.Input{Name: "raw record", Description: "fixture", ExternalID: "17", Source: "fixture"})
	check(t, err)
	_, err = r.Send("main", "bind the real submission schema")
	check(t, err)
	mainOne := waitHeld("main")
	var catalog struct {
		Callable map[string]string `json:"callable"`
	}
	check(t, json.Unmarshal([]byte(callTurn(mainOne.turn, "discover_contest", map[string]string{})), &catalog))
	rawTool := catalog.Callable["answer.send"]
	if rawTool == "" {
		t.Fatal("raw submission tool was not advertised")
	}
	rawResult := callTurn(mainOne.turn, rawTool, map[string]any{
		"solution": "raw-flag", "target": "17", "confirmation": true,
	})
	bound := callTurn(mainOne.turn, "bind_flag_submission", map[string]string{
		"method": "answer.send", "flag_path": "/solution", "challenge_path": "/target",
		"constants_json": `{"confirmation":true}`, "verdict_path": "/correct",
		"accepted_values": `[true]`, "rejected_values": `[false]`,
	})
	if !strings.Contains(bound, `"bound":true`) {
		t.Fatalf("binding failed: %s", bound)
	}
	// A previously advertised native tool remains directly callable. Runtime
	// does not add a second pre-send policy after MCP has exposed the tool.
	rawSent := call(t, mainOne.turn, rawTool, map[string]any{
		"solution": "good-flag", "target": "18", "confirmation": true,
	}, false)
	if !strings.Contains(rawSent, "accepted by fixture") || answerCalls.Load() != 2 {
		t.Fatalf("native tool did not reach the MCP: %s calls=%d", rawSent, answerCalls.Load())
	}
	var rawObservation struct {
		Ref string `json:"observation_ref"`
	}
	check(t, json.Unmarshal([]byte(rawResult), &rawObservation))
	if rawObservation.Ref == "" {
		t.Fatalf("raw observation missing: %s", rawResult)
	}
	rawSolver, err := p.NewSession(first.ID, "", "solver")
	check(t, err)
	rawFlag, _, err := p.ReportFlag(rawSolver.ID, "raw-flag")
	check(t, err)

	// Finish the first Main turn and register the receipt in a separate turn.
	// The second turn has a fresh observation index and must load SQLite.
	close(mainOne.done)
	_, err = r.Send("main", "record the previous turn's accepted observation")
	check(t, err)
	mainTwo := waitHeld("main")
	recorded := callTurn(mainTwo.turn, "record_submission_observation", map[string]string{
		"observation_ref": rawObservation.Ref, "flag_id": rawFlag.ID,
		"status": "accepted", "evidence": "accepted by fixture",
	})
	if !strings.Contains(recorded, `"status":"ACCEPTED"`) {
		t.Fatalf("cross-turn receipt failed: %s", recorded)
	}

	second, _, err := r.Import(project.Input{Name: "controlled", Description: "fixture", ExternalID: "18", Source: "fixture"})
	check(t, err)
	sessions, err := p.Sessions(second.ID)
	check(t, err)
	var triageID string
	for _, session := range sessions {
		if session.Role == "triage" {
			triageID = session.ID
		}
	}
	if triageID == "" {
		t.Fatal("missing triage session")
	}
	if _, err := r.Delegate(triageID, "solver", "find the accepted flag"); err != nil {
		t.Fatal(err)
	}
	solverTurn := waitHeld("solver")
	beforeCalls := answerCalls.Load()
	var submitted map[string]any
	check(t, json.Unmarshal([]byte(callTurn(solverTurn.turn, "submit_flag", map[string]any{"value": "good-flag"})), &submitted))
	if submitted["status"] != "ACCEPTED" || submitted["duplicate"] != false || submitted["observation_ref"] == "" {
		t.Fatalf("controlled submission response: %+v", submitted)
	}
	if answerCalls.Load() != beforeCalls+1 {
		t.Fatalf("platform calls=%d, want %d", answerCalls.Load(), beforeCalls+1)
	}
	cachedInitializes := initializeCalls.Load()
	cachedLists := listCalls.Load()
	flagID, _ := submitted["flag_id"].(string)
	var duplicate map[string]any
	check(t, json.Unmarshal([]byte(callTurn(solverTurn.turn, "submit_flag", map[string]any{"flag_id": flagID})), &duplicate))
	if duplicate["status"] != "ACCEPTED" || duplicate["duplicate"] != true || answerCalls.Load() != beforeCalls+1 {
		t.Fatalf("duplicate was not suppressed: %+v calls=%d", duplicate, answerCalls.Load())
	}
	var status string
	check(t, p.DB.QueryRow("SELECT status FROM flags WHERE id=?", flagID).Scan(&status))
	if status != "ACCEPTED" {
		t.Fatalf("flag status=%q", status)
	}
	close(solverTurn.done)

	submitNew := func(externalID, name, value, want string) string {
		t.Helper()
		challenge, _, err := r.Import(project.Input{Name: name, Description: "fixture", ExternalID: externalID, Source: "fixture"})
		check(t, err)
		sessions, err := p.Sessions(challenge.ID)
		check(t, err)
		triage := ""
		for _, session := range sessions {
			if session.Role == "triage" {
				triage = session.ID
			}
		}
		if _, err := r.Delegate(triage, "solver", "submit "+value); err != nil {
			t.Fatal(err)
		}
		turn := waitHeld("solver")
		var response map[string]any
		check(t, json.Unmarshal([]byte(callTurn(turn.turn, "submit_flag", map[string]any{"value": value})), &response))
		if response["status"] != want {
			t.Fatalf("%s status=%v, want %s (%+v)", value, response["status"], want, response)
		}
		flagID, _ := response["flag_id"].(string)
		var got string
		check(t, p.DB.QueryRow("SELECT status FROM flags WHERE id=?", flagID).Scan(&got))
		if got != want {
			t.Fatalf("%s db status=%s, want %s", value, got, want)
		}
		if want == "UNKNOWN" {
			var receipt string
			check(t, p.DB.QueryRow("SELECT receipt FROM flags WHERE id=?", flagID).Scan(&receipt))
			if !strings.Contains(receipt, `"observation_ref"`) || !strings.Contains(receipt, "judging queued") {
				t.Fatalf("unknown receipt lost observation: %s", receipt)
			}
		}
		close(turn.done)
		return flagID
	}
	submitNew("19", "rejected", "bad-flag", "REJECTED")
	submitNew("20", "ambiguous", "ambiguous-flag", "UNKNOWN")
	if initializeCalls.Load() != cachedInitializes || listCalls.Load() != cachedLists {
		t.Fatalf("submissions reinitialized MCP: initialize %d->%d, tools/list %d->%d",
			cachedInitializes, initializeCalls.Load(), cachedLists, listCalls.Load())
	}
	close(mainTwo.done)
}
