package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/settings"
)

func await(t *testing.T, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Loss of a submit response must lead to lookup after restart, not a replay.
func TestAutomaticCompetition(t *testing.T) {
	var submits, lists atomic.Int32
	type obj = map[string]any
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int
			Method string
			Params struct {
				Name      string
				Arguments map[string]string
			}
		}
		if e := json.NewDecoder(r.Body).Decode(&q); e != nil {
			t.Error(e)
			return
		}
		tool := func(name string, args ...string) obj {
			props := obj{}
			for _, a := range args {
				props[a] = obj{"type": "string"}
			}
			return obj{"name": name, "inputSchema": obj{"type": "object", "properties": props, "required": args}}
		}
		var result obj
		switch q.Method {
		case "initialize":
			result = obj{"protocolVersion": "2025-06-18"}
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result = obj{"tools": []any{tool("list_challenges"), tool("submit_flag", "id", "flag", "request_id"), tool("submission_status", "request_id")}}
		case "tools/call":
			switch q.Params.Name {
			case "list_challenges":
				lists.Add(1)
				result = obj{"structuredContent": obj{"challenges": []obj{{"id": "remote-1", "name": "Demo", "description": "Test material"}}}}
			case "submit_flag":
				submits.Add(1)
				if q.Params.Arguments["id"] != "remote-1" || q.Params.Arguments["flag"] != "example" {
					t.Error("payload mismatch")
				}
				w.WriteHeader(503)
				return
			case "submission_status":
				result = obj{"structuredContent": obj{"request_id": q.Params.Arguments["request_id"], "status": "correct"}}
			default:
				t.Errorf("unexpected call %q", q.Params.Name)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(obj{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	defer mock.Close()
	cfg, e := settings.Load(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	cfg.Servers["demo"] = contest.Config{URL: mock.URL}
	p, e := project.Create(cfg.Root, "example", "auto")
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	r, e := Open(t.Context(), p, cfg, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	now := time.Now()
	wp := false
	if e := r.Configure("demo", now.Add(time.Hour).Format(time.RFC3339), now.Add(2*time.Hour).Format(time.RFC3339), &wp); e != nil {
		t.Fatal(e)
	}
	d, e := r.Discover(t.Context())
	if e != nil || len(d.Mapping) != 3 || lists.Load() != 0 {
		t.Fatalf("discovery %v %v", d, e)
	}
	if e := r.Schedule(now.Add(-time.Minute).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)); e != nil {
		t.Fatal(e)
	}
	var triage project.Session
	await(t, func() bool {
		ss, _ := p.Sessions("")
		for _, s := range ss {
			if s.Role == "triage" {
				triage = s
				return true
			}
		}
		return false
	})
	s, e := r.Delegate(triage.ID, "solver", "fixture")
	if e != nil {
		t.Fatal(e)
	}
	for i := range 2 {
		_, fresh, e := r.Report(s.ID, "example")
		if e != nil || fresh != (i == 0) {
			t.Fatal(e, fresh)
		}
	}
	status := func(want string) bool { flags, _ := p.Flags(); return len(flags) == 1 && flags[0].Status == want }
	await(t, func() bool { return status("UNKNOWN") })
	r.Close()
	reopened, e := Open(context.Background(), p, cfg, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	await(t, func() bool { return status("ACCEPTED") })
	if submits.Load() != 1 {
		t.Fatal("duplicate submission")
	}
	cs, _ := p.Challenges()
	if len(cs) != 1 || cs[0].Version != 1 {
		t.Fatal("duplicate intake")
	}
}

func TestSessionFileBoundary(t *testing.T) {
	root := t.TempDir()
	cfg, _ := settings.Load(root)
	p, e := project.Create(root, "demo", "manual")
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	c, _, e := p.Import(project.Input{Name: "item", Description: "source content"})
	if e != nil {
		t.Fatal(e)
	}
	s, e := p.NewSession(c.ID, "", "solver")
	if e != nil {
		t.Fatal(e)
	}
	r := Runtime{Config: cfg, P: p}
	for _, path := range []string{"../project.db", "a/../../x", ".research/run.json", "x:y", "/tmp/test"} {
		if _, e := r.file(s, args{"path": path, "area": "work"}, "write"); e == nil {
			t.Errorf("permitted %s", path)
		}
	}
	if _, e := r.file(s, args{"path": "description.md", "area": "source"}, "write"); e == nil {
		t.Fatal("source writable")
	}
	if _, e := r.file(s, args{"path": "example/a", "text": "ok", "area": "work"}, "write"); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(s.SourceDir, filepath.Join(s.WorkDir, "out")); e == nil {
		if _, e := r.file(s, args{"path": "out/description.md", "area": "work"}, "write"); e == nil {
			t.Fatal("link escape")
		}
	}
}
