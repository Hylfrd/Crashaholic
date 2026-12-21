package test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Model and competition are both local fixtures. Discovery and listing must
// leave the project empty, even while the operator's run switch is on.
func TestMainOwnsContestIntake(t *testing.T) {
	var lists atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     int
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Error(err)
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
   {"name":"list_challenges","inputSchema":{"type":"object","properties":{"difficulty":{"type":"string"},"page":{"type":"integer"}}}},
   {"name":"get_challenge","inputSchema":{"type":"object","properties":{"challenge_id":{"type":"string"}}}},
   {"name":"read_attachment","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{"challenge_id":{},"filename":{},"encoding":{}}}}
  ]}`
		case "tools/call":
			a := m.Params.Arguments
			switch m.Params.Name {
			case "list_challenges":
				lists.Add(1)
				if a["difficulty"] != "easy" || a["page"] != float64(2) {
					t.Error("lost filters")
				}
				result = `{"challenges":[{"id":"A","title":"one"},{"id":"B","title":"two"},{"id":"C","title":"other"}]}`
			case "get_challenge":
				if a["challenge_id"] == "C" {
					t.Error("unselected challenge fetched")
				}
				result = fmt.Sprintf(`{"data":{"challenge":{"id":%q,"title":"fixture"},"attachments":[{"filename":"note.txt","size_bytes":2,"sha256":"2689367b205c16ce32ed4200942b8b8b1e262dfc70d9bc9fbc77c49699a4f1df"}],"hints":["public",{"locked":true,"text":"hidden"}]}}`, a["challenge_id"])
			case "read_attachment":
				result = `{"download_url":"https://example.invalid/blocked"}`
				if a["challenge_id"] == "B" {
					result = `{"encoding":"base64","content":"b2s="}`
				}
			default:
				t.Error("unexpected operation", m.Params.Name)
			}
			result = `{"structuredContent":` + result + `}`
		default:
			t.Error("unexpected method", m.Method)
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, m.ID, result)
	}))
	defer srv.Close()
	cfg, e := settings.Load(t.TempDir())
	check(t, e)
	cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
	cfg.Servers["sample"] = contest.Config{URL: srv.URL}
	p, e := project.Create(cfg.Root, "main-intake", "auto")
	check(t, e)
	defer p.Close()
	starts := make(chan agent.LocalTurn, 4)
	r, e := rt.Open(t.Context(), p, cfg, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		<-ctx.Done()
		return "", ctx.Err()
	})
	check(t, e)
	defer r.Close()
	check(t, r.Configure("sample", time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339), nil))
	_, e = r.SendFiles("main", "fixture", nil)
	check(t, e)
	main := receiveTurn(t, starts)
	call := func(name, input string, fail bool) string {
		t.Helper()
		for _, tool := range main.Tools {
			if tool.Name() == name {
				v, e := tool.Call(t.Context(), json.RawMessage(input), nil)
				check(t, e)
				if v.IsError != fail {
					t.Fatalf("%s: %s", name, v.Flatten())
				}
				return v.Flatten()
			}
		}
		t.Fatalf("missing %s", name)
		return ""
	}
	for _, v := range main.Tools {
		switch v.Name() {
		case "solver_limit", "project_control", "set_schedule":
			t.Fatalf("unexpected config tool %s", v.Name())
		}
	}
	old := call("contest_catalog", `{"kind":"challenges","difficulty":"easy","page":2}`, false)
	direct := call("list_challenges", `{"difficulty":"easy","page":2}`, false)
	if old != direct || !strings.Contains(direct, `"external_id":"C"`) {
		t.Fatal("Main directory alias did not return the catalog")
	}
	if rows, err := p.Challenges(); err != nil || len(rows) != 0 {
		t.Fatal("catalog read created local challenges", err)
	}
	const selection = `{"server":"sample","external_ids":"A,B"}`
	call("contest_import", selection, true)
	check(t, r.PauseFromUI(false))
	got := call("contest_import", selection, false)
	triage := receiveTurn(t, starts)
	for _, v := range triage.Tools {
		if strings.HasPrefix(v.Name(), "contest_") || v.Name() == "review_receipt" || v.Name() == "list_challenges" || v.Name() == "list_categories" || v.Name() == "list_contests" {
			t.Fatal("contest tool leaked")
		}
	}
	rows, e := p.Challenges()
	check(t, e)
	if len(rows) != 1 || rows[0].ExternalID != "B" || lists.Load() != 2 || !strings.Contains(got, "note.txt") {
		t.Fatal(rows, got)
	}
	in, e := p.Input(rows[0].ID)
	check(t, e)
	if string(in.Attachments["note.txt"]) != "ok" || len(in.Hints) != 1 || in.Hints[0] != "public" {
		t.Fatal("sibling attachments or public hints lost")
	}
}

func TestMainReviewsPlatformReceipts(t *testing.T) {
	var submissions atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var rpc struct {
			ID     int
			Method string
			Params struct {
				Name      string
				Arguments map[string]string
			}
		}
		if err := json.NewDecoder(req.Body).Decode(&rpc); err != nil {
			t.Error(err)
			return
		}
		result := ""
		switch rpc.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18"}`
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result = `{"tools":[{"name":"submit_flag","inputSchema":{"type":"object","properties":{"challenge_id":{},"flag":{}}}}]}`
		case "tools/call":
			if rpc.Params.Name != "submit_flag" {
				t.Error(rpc.Params.Name)
				return
			}
			submissions.Add(1)
			result = `{"structuredContent":{"success":true,"data":{"feedback":"本次答案未达到要求，本题未通过。"}}}`
		default:
			t.Error(rpc.Method)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, rpc.ID, result)
	}))
	defer srv.Close()
	cfg, e := settings.Load(t.TempDir())
	check(t, e)
	cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
	cfg.Servers["sample"] = contest.Config{URL: srv.URL}
	p, e := project.Create(cfg.Root, "receipts", "auto")
	check(t, e)
	defer p.Close()
	c, _, e := p.Import(project.Input{Name: "fixture", Source: "sample", ExternalID: "case"})
	check(t, e)
	s, e := p.NewSession(c.ID, "", "solver")
	check(t, e)
	f, _, e := p.ReportFlag(s.ID, "example")
	check(t, e)
	starts := make(chan agent.LocalTurn, 4)
	r, e := rt.Open(t.Context(), p, cfg, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		if v.Role == "main" {
			starts <- v
		}
		<-ctx.Done()
		return "", ctx.Err()
	})
	check(t, e)
	defer r.Close()
	check(t, r.Configure("sample", time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339), nil))
	check(t, r.PauseFromUI(false))
	main := receiveTurn(t, starts)
	if !strings.Contains(main.Message, f.ID) {
		t.Fatal("missing receipt review")
	}
	check(t, r.PauseFromUI(true))
	for _, tool := range main.Tools {
		if tool.Name() != "review_receipt" {
			continue
		}
		call := func(action, evidence string, fail bool) string {
			t.Helper()
			raw, _ := json.Marshal(map[string]string{"action": action, "flag_id": f.ID, "evidence": evidence})
			v, e := tool.Call(t.Context(), raw, nil)
			check(t, e)
			if v.IsError != fail {
				t.Fatalf("%s: %s", action, v.Flatten())
			}
			return v.Flatten()
		}
		const evidence = "本次答案未达到要求，本题未通过。"
		if !strings.Contains(call("list", "", false), evidence) {
			t.Fatal("missing platform data")
		}
		call("accepted", "not in response", true)
		call("accepted", "通过。", true)
		call("unknown", "", false)
		call("rejected", evidence, false)
		call("accepted", evidence, true)
		flags, e := p.CurrentFlags()
		check(t, e)
		if len(flags) != 1 || flags[0].Status != "REJECTED" || !strings.Contains(flags[0].Receipt, evidence) || submissions.Load() != 1 {
			t.Fatal("receipt lost or duplicated")
		}
		return
	}
	t.Fatal("Main missing review tool")
}
