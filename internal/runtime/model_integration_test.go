package runtime

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/settings"
	"github.com/Autumn-27/norma/transcript"
)

// Use the real model adapter, tool dispatcher, SQLite queue and transcript
// store. A blocked final response keeps the solver live while the user chats.
func TestProjectModelDeliveryWhileSolverRunning(t *testing.T) {
	root := t.TempDir()
	c, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(root, "Fixture", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	solverPending, finishSolver := make(chan struct{}), make(chan struct{})
	var pendingOnce sync.Once
	evidence := regexp.MustCompile("evidence_id=(t[0-9]+)")
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var system, observed string
		for _, m := range req.Messages {
			switch m.Role {
			case "system", "developer":
				system += string(m.Content)
			case "tool":
				observed += string(m.Content)
			}
		}
		reply := func(text string) {
			fmt.Fprintf(w, `{"id":"mock","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, text)
		}
		call := func(name, args string) {
			fmt.Fprintf(w, `{"id":"mock","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"id-%s","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`, name, name, args)
		}
		switch {
		case strings.Contains(system, "Role: main"):
			reply("main received")
			return
		case strings.Contains(system, "Role: writeup"):
			if observed == "" {
				call("publish_writeup", `{"text":"# Local fixture"}`)
				return
			}
			reply("local writeup")
			return
		case strings.Contains(system, "Role: triage"):
			if observed == "" {
				call("delegate_agent", `{"role":"solver","task":"Return the provided fixture value"}`)
				return
			}
		case strings.Contains(system, "Role: solver"):
			if observed == "" {
				call("report_flag", `{"value":"flag{local-fixture}"}`)
				return
			}
			pendingOnce.Do(func() { close(solverPending) })
			select {
			case <-finishSolver:
			case <-r.Context().Done():
				return
			}
		default:
			t.Error("missing role in project prompt")
			reply("missing role")
			return
		}
		match := evidence.FindStringSubmatch(observed)
		if len(match) < 2 {
			t.Error("model did not receive the recorded tool evidence")
			reply("no evidence")
			return
		}
		call("research_status", fmt.Sprintf(`{"status":"completed","summary":"fixture delivered","evidence_ids":[%q]}`, match[1]))
	}))
	defer remote.Close()
	t.Setenv("CTFAGENT_TEST_MODEL_KEY", "fixture-only")
	c.Models["default"] = settings.Model{Provider: "openai", Name: "fixture-model", BaseURL: remote.URL + "/v1", Key: "CTFAGENT_TEST_MODEL_KEY"}
	rt, err := Open(t.Context(), p, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	defer close(finishSolver)
	ch, _, err := rt.Import(project.Input{Name: "Example", Description: "This is a local fixture."})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-solverPending:
	case <-time.After(10 * time.Second):
		events, _ := p.Events(0)
		t.Fatalf("solver did not reach the completion step: %+v", events)
	}
	flags, err := p.Flags()
	if err != nil || len(flags) != 1 || flags[0].Value != "flag{local-fixture}" || flags[0].ChallengeID != ch.ID || flags[0].Status != "DELIVERED" {
		t.Fatalf("flag missing before turn finished: %+v, %v", flags, err)
	}
	solver, err := p.Session(flags[0].SessionID)
	if err != nil || solver.Role != "solver" {
		t.Fatalf("invalid solver: %+v %v", solver, err)
	}
	triage, err := p.Session(solver.ParentID)
	if err != nil || triage.Role != "triage" || triage.ChallengeID != ch.ID {
		t.Fatalf("incorrect parent: %+v %v", triage, err)
	}
	turn, err := rt.Send("main", "independent user message")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		var state, result string
		if err := p.DB.QueryRow("SELECT status,result FROM turns WHERE id=?", turn).Scan(&state, &result); err != nil {
			t.Fatal(err)
		}
		if state == "completed" && result == "main received" {
			break
		}
		if time.Now().After(deadline) || (state != "queued" && state != "running") {
			t.Fatalf("main turn %s / %s", state, result)
		}
		time.Sleep(10 * time.Millisecond)
	}
	main, err := p.Session(p.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	var writer project.Session
	for {
		events, err := p.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		ready := false
		for _, e := range events {
			if e.Kind == "writeup_ready" && e.ChallengeID == ch.ID {
				writer, err = p.Session(e.SessionID)
				if err != nil || writer.Role != "writeup" || writer.ParentID != solver.ID {
					t.Fatalf("invalid writeup session: %+v %v", writer, err)
				}
				path := filepath.Join(ch.Dir, "writeup.md")
				body, err := os.ReadFile(path)
				if err != nil || e.Detail != path || strings.TrimSpace(string(body)) != "# Local fixture" {
					t.Fatalf("writeup event without published content: %+v %v", e, err)
				}
			}
			if writer.ID != "" && e.SessionID == writer.ID && e.Kind == "completed" {
				ready = true
			}
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("writeup did not finish: %+v", events)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, s := range []project.Session{main, triage, solver, writer} {
		dir := filepath.Join(p.Dir, "session")
		if s.Role != "main" {
			dir = filepath.Join(dir, filepath.Base(ch.Dir))
		}
		records, err := transcript.NewStore(dir).Load(filepath.Join(dir, s.ID+".jsonl"))
		if err != nil || len(records) < 2 {
			t.Fatalf("%s missing history: %v, %d", s.Role, err, len(records))
		}
		raw, _ := json.Marshal(records)
		if strings.Contains(string(raw), "independent user message") != (s.Role == "main") {
			t.Fatalf("incorrect message history for %s", s.Role)
		}
	}
}
