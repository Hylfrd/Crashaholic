package test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

// Four missing environments, five reference-only documents. Do not start any
// child or turn the caller's summary into a local source, even across reopen.
func TestBatchMaterialsBeforeDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var m struct {
			ID     int
			Method string
			Params struct {
				Name      string
				Arguments map[string]string
			}
		}
		if err := json.NewDecoder(req.Body).Decode(&m); err != nil {
			t.Error(err)
			return
		}
		var out string
		switch m.Method {
		case "initialize":
			out = `{"protocolVersion":"2025-06-18"}`
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			out = `{"tools":[{"name":"get_challenge","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{"challenge_id":{}}}}]}`
		case "tools/call":
			if m.Params.Name != "get_challenge" {
				t.Error(m.Params.Name)
				return
			}
			id := m.Params.Arguments["challenge_id"]
			files := `[{"filename":"note.txt","size_bytes":2,"inline_readable":false,"download_url":"https://example.invalid/private","requires_auth":false}]`
			if id == "4" {
				files = "[]"
			}
			out = fmt.Sprintf(`{"structuredContent":{"challenge":{"id":%q,"title":"doc%s","description":"  original\n","has_container":%t},"attachments":%s,"active_instance":null}}`, id, id, id <= "4", files)
		default:
			t.Error(m.Method)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, m.ID, out)
	}))
	defer srv.Close()
	cfg, e := settings.Load(t.TempDir())
	check(t, e)
	cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
	cfg.Servers["sample"] = contest.Config{URL: srv.URL}
	p, e := project.Create(cfg.Root, "drafts", "manual")
	check(t, e)
	defer p.Close()
	turns := make(chan agent.LocalTurn, 10)
	run := func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		turns <- v
		<-ctx.Done()
		return "", ctx.Err()
	}
	r, e := rt.Open(t.Context(), p, cfg, run)
	check(t, e)
	defer func() { r.Close() }()
	check(t, r.Configure("sample", "", "", nil))
	_, e = r.SendFiles("main", "pick six", nil)
	check(t, e)
	main := receiveTurn(t, turns)
	reviewCall(t, main, "conversation_create", map[string]string{"name": "doc1", "description": "summary", "category": "demo"}, true)
	batch := reviewCall(t, main, "contest_import", map[string]string{"server": "sample", "external_ids": "1,2,3,4,5,6"}, false)
	if strings.Count(batch, `"state":"pending"`) != 6 || strings.Count(batch, "环境未就绪") != 4 || strings.Contains(batch, "example.invalid") {
		t.Fatal(batch)
	}
	count := func(query string, want int) {
		t.Helper()
		var n int
		check(t, p.DB.QueryRow(query).Scan(&n))
		if n != want {
			t.Fatalf("%s: %d, want %d", query, n, want)
		}
	}
	count("SELECT count(*) FROM challenges", 0)
	count("SELECT count(*) FROM turns", 1)
	count("SELECT count(*) FROM events WHERE kind='progress' AND detail LIKE '6 题%待补 6%'", 1)
	r.Close()
	r, e = rt.OpenPaused(t.Context(), p, cfg, run)
	check(t, e)
	count("SELECT count(*) FROM material_drafts", 6)
	count("SELECT count(*) FROM sessions", 1)
	_, e = r.SendFiles("main", "supplement 5", []project.Upload{{Name: "note.txt", Data: []byte("ok")}})
	check(t, e)
	main = receiveTurn(t, turns)
	if got := reviewCall(t, main, "material_drafts", map[string]string{}, false); !strings.Contains(got, "doc5") {
		t.Fatal(got)
	}
	got := reviewCall(t, main, "material_supplement", map[string]string{"external_id": "5"}, false)
	if !strings.Contains(got, `"state":"queued"`) {
		t.Fatal(got)
	}
	if v := receiveTurn(t, turns); v.Role != "triage" {
		t.Fatal(v.Role)
	}
	reviewCall(t, main, "material_supplement", map[string]string{"external_id": "5"}, true)
	count("SELECT count(*) FROM material_drafts", 5)
	count("SELECT count(*) FROM turns WHERE request_key LIKE 'intake:%'", 1)
	cs, e := p.Challenges()
	check(t, e)
	if len(cs) != 1 {
		t.Fatal(cs)
	}
	in, e := p.Input(cs[0].ID)
	check(t, e)
	if in.Description != "  original\n" || in.Source != "sample" || in.ExternalID != "5" || string(in.Attachments["note.txt"]) != "ok" || !strings.Contains(string(in.Manifest), "verified") {
		t.Fatal("original or verified manifest lost")
	}
}
