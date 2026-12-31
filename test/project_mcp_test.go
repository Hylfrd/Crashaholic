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

// Every business name and field in this fixture is intentionally unfamiliar.
func TestProjectMCPUsesObservedSemantics(t *testing.T) {
	var notes atomic.Int32
	var retryCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var m struct {
			ID     int
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if json.NewDecoder(req.Body).Decode(&m) != nil {
			t.Error("bad request")
			return
		}
		result := ""
		switch m.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18"}`
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result = `{"tools":[
			  {"name":"inventory.alpha","description":"Read an opaque collection","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","required":["collection"],"properties":{"collection":{"type":"string"}}}},
			  {"name":"node.detail","description":"Read current target information","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{}}},
			  {"name":"room.note-v2","description":"Save a project note","inputSchema":{"type":"object","required":["title"],"properties":{"title":{"type":"string"}}}},
			  {"name":"room.retryable","description":"May fail before taking effect","inputSchema":{"type":"object","required":["value"],"properties":{"value":{"type":"string"}}}}
			]}`
		case "tools/call":
			switch m.Params.Name {
			case "inventory.alpha":
				if m.Params.Arguments["collection"] != "odd-set" {
					t.Errorf("unexpected read arguments: %v", m.Params.Arguments)
				}
				result = `{"structuredContent":{"result":{"rows":[
				  {"code":"17","title":"odd one","body":"solve me","group":"misc","payload":"aGVsbG8=","public_hint":"try the odd path","node":{"host":"127.0.0.1","port":31337}},
				  {"code":"18","title":"ambiguous one","body":"return a pending verdict"}
				]}}}`
			case "node.detail":
				result = `{"structuredContent":{"lease":{"host":"10.0.0.9","port":4444}}}`
			case "room.note-v2":
				title, _ := m.Params.Arguments["title"].(string)
				if title != "test" && title != "new" {
					t.Errorf("unexpected note arguments: %v", m.Params.Arguments)
				}
				notes.Add(1)
				result = `{"content":[{"type":"text","text":"saved"}]}`
			case "room.retryable":
				if m.Params.Arguments["value"] != "retry" {
					t.Errorf("unexpected retry arguments: %v", m.Params.Arguments)
				}
				if retryCalls.Add(1) == 1 {
					result = `{"isError":true,"content":[{"type":"text","text":"temporary tool failure"}]}`
				} else {
					result = `{"content":[{"type":"text","text":"applied"}]}`
				}
			default:
				t.Errorf("unexpected tool: %s", m.Params.Name)
				return
			}
		default:
			t.Errorf("unexpected method: %s", m.Method)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, m.ID, result)
	}))
	defer srv.Close()

	for _, mode := range []string{"manual", "auto"} {
		t.Run(mode, func(t *testing.T) {
			cfg := fixtureConfig(t)
			cfg.Servers["fixture"] = contest.Config{URL: srv.URL}
			p, err := project.Create(cfg.Root, "project", mode)
			check(t, err)
			defer p.Close()
			turns := make(chan agent.LocalTurn, 6)
			r, err := rt.Open(t.Context(), p, cfg, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
				turns <- v
				<-ctx.Done()
				return "", ctx.Err()
			})
			check(t, err)
			defer r.Close()
			check(t, r.Configure("fixture", "", "", nil))
			if mode == "auto" {
				check(t, r.Schedule(time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339)))
			}
			check(t, r.PauseFromUI(false))
			_, err = r.SendFiles("main", "list and register the selected challenge", nil)
			check(t, err)
			main := receiveTurn(t, turns)

			tools := map[string]bool{}
			for _, tool := range main.Tools {
				tools[tool.Name()] = true
				if tool.Name() == "bash" || strings.HasPrefix(tool.Name(), "task_") {
					t.Fatal("unmanaged tool leaked to Main", tool.Name())
				}
			}
			for _, wanted := range []string{"challenge_from_observation", "record_submission_observation", "discover_contest", "conversation_create", "conversation_update"} {
				if !tools[wanted] {
					t.Fatalf("%s: missing %s", mode, wanted)
				}
			}

			var catalog struct {
				Callable map[string]string `json:"callable"`
			}
			check(t, json.Unmarshal([]byte(call(t, main, "discover_contest", map[string]string{}, false)), &catalog))
			inspected := call(t, main, "discover_contest", map[string]string{"method": "room.note-v2"}, false)
			if !strings.Contains(inspected, "input_schema") || strings.Contains(inspected, "bindings") {
				t.Fatalf("bad discovery: %s", inspected)
			}

			invoke := func(method string, input any, fail bool) string {
				t.Helper()
				return call(t, main, catalog.Callable[method], input, fail)
			}
			retryCalls.Store(0)
			retryArgs := map[string]string{"value": "retry"}
			if got := invoke("room.retryable", retryArgs, true); !strings.Contains(got, "temporary tool failure") {
				t.Fatalf("first retryable failure: %s", got)
			}
			if got := invoke("room.retryable", retryArgs, false); !strings.Contains(got, "applied") {
				t.Fatalf("retry after remote error was blocked: %s", got)
			}
			if again := invoke("room.retryable", retryArgs, false); !strings.Contains(again, "applied") || retryCalls.Load() != 3 {
				t.Fatalf("repeated request did not reach the MCP: %s calls=%d", again, retryCalls.Load())
			}
			invoke("room.note-v2", map[string]any{"title": 3}, true)
			notesBefore := notes.Load()
			note := map[string]string{"title": "test"}
			invoke("room.note-v2", note, false)
			invoke("room.note-v2", note, false)
			if notes.Load() != notesBefore+2 {
				t.Fatalf("repeated mutation did not reach the MCP: calls=%d", notes.Load()-notesBefore)
			}
			var inventory struct {
				Ref  string          `json:"observation_ref"`
				Data json.RawMessage `json:"data"`
			}
			check(t, json.Unmarshal([]byte(invoke("inventory.alpha", map[string]any{"collection": "odd-set"}, false)), &inventory))
			if inventory.Ref == "" || !strings.Contains(string(inventory.Data), `"rows"`) {
				t.Fatal("raw observation was not retained")
			}
			var environmentObservation struct {
				Ref string `json:"observation_ref"`
			}
			check(t, json.Unmarshal([]byte(invoke("node.detail", map[string]any{}, false)), &environmentObservation))
			if environmentObservation.Ref == "" {
				t.Fatal("second observation missing")
			}
			spec := map[string]any{
				"external_id": map[string]string{"from": "/result/rows/0/code"},
				"name":        map[string]string{"from": "/result/rows/0/title"},
				"description": map[string]string{"from": "/result/rows/0/body"},
				"category":    "misc",
				"environment": map[string]string{"from": "/lease", "observation_ref": environmentObservation.Ref},
				"hints":       []map[string]string{{"from": "/result/rows/0/public_hint"}},
				"attachments": []map[string]any{{
					"name": "hello.txt", "base64": map[string]string{"from": "/result/rows/0/payload"},
				}},
			}
			unproven := map[string]any{
				"external_id": "17", "name": "paraphrased",
				"description": "not copied from the MCP result",
			}
			call(t, main, "challenge_from_observation", map[string]any{"observation_ref": inventory.Ref, "spec": unproven}, true)
			params := map[string]any{"observation_ref": inventory.Ref, "spec": spec}
			registered := call(t, main, "challenge_from_observation", params, false)
			if !strings.Contains(registered, `"state":"queued"`) {
				t.Fatal(registered)
			}
			triage := receiveTurn(t, turns)
			if triage.Role != "triage" {
				t.Fatalf("registration did not reach Triage: %s", triage.Role)
			}
			for _, tool := range triage.Tools {
				if strings.HasPrefix(tool.Name(), "mcp__project_") || tool.Name() == "challenge_from_observation" ||
					tool.Name() == "record_submission_observation" || tool.Name() == "discover_contest" || tool.Name() == "read_observation" {
					t.Fatalf("project MCP capability leaked to %s: %s", triage.Role, tool.Name())
				}
			}
			challenges, err := p.Challenges()
			check(t, err)
			if len(challenges) != 1 {
				t.Fatal(challenges)
			}
			ch := challenges[0]
			in, err := p.Input(ch.ID)
			check(t, err)
			if ch.Source != "fixture" || ch.ExternalID != "17" || in.Description != "solve me" || len(in.Hints) != 1 ||
				in.Hints[0] != "try the odd path" || fileText(t, in, "hello.txt") != "hello" {
				t.Fatal("observation values were not preserved", ch, in)
			}
			slot, err := p.EnvironmentSlot(ch.ID, "primary")
			check(t, err)
			if !strings.Contains(slot.Connection, "10.0.0.9") {
				t.Fatal("environment slot was not preserved", slot)
			}
			if !strings.Contains(string(in.Manifest), "\"sha256\"") {
				t.Fatal("verified manifest missing")
			}
			repeated := call(t, main, "challenge_from_observation", params, false)
			if !strings.Contains(repeated, `"state":"unchanged"`) {
				t.Fatal(repeated)
			}

			secondSpec := map[string]any{
				"external_id": map[string]string{"from": "/result/rows/1/code"},
				"name":        map[string]string{"from": "/result/rows/1/title"},
				"description": map[string]string{"from": "/result/rows/1/body"},
			}
			call(t, main, "challenge_from_observation", map[string]any{"observation_ref": inventory.Ref, "spec": secondSpec}, false)
			challenges, err = p.Challenges()
			check(t, err)
			var other project.Challenge
			for _, candidate := range challenges {
				if candidate.ExternalID == "18" {
					other = candidate
				}
			}
			if other.ID == "" {
				t.Fatal("second observed challenge missing")
			}
			if _, err := p.DB.Exec("UPDATE challenge_control SET reason='needs_human',detail='fixture missing environment' WHERE challenge_id=?", other.ID); err != nil {
				t.Fatal(err)
			}
			secondSpec["environment"] = map[string]string{
				"from": "/lease", "observation_ref": environmentObservation.Ref,
			}
			resumed := call(t, main, "challenge_from_observation", map[string]any{"observation_ref": inventory.Ref, "spec": secondSpec}, false)
			if !strings.Contains(resumed, `"state":"unchanged"`) {
				t.Fatal(resumed)
			}
			other, err = p.Challenge(other.ID)
			check(t, err)
			otherSlot, err := p.EnvironmentSlot(other.ID, "primary")
			check(t, err)
			var reason string
			check(t, p.DB.QueryRow("SELECT reason FROM challenge_control WHERE challenge_id=?", other.ID).Scan(&reason))
			if other.Version != 1 || !strings.Contains(otherSlot.Connection, "10.0.0.9") || reason != "" {
				t.Fatalf("re-registration did not resume slot: v%d slot=%+v reason=%q", other.Version, otherSlot, reason)
			}
			notesBefore = notes.Load()
			// Flip the durable option without cancelling this turn's context.
			// The removed guard used to re-read this state and reject locally.
			_, err = p.DB.Exec("UPDATE options SET paused=1 WHERE id=1")
			check(t, err)
			invoke("room.note-v2", map[string]string{"title": "new"}, false)
			if notes.Load() != notesBefore+1 {
				t.Fatalf("call made after pause did not reach the MCP: calls=%d", notes.Load()-notesBefore)
			}
		})
	}
}
