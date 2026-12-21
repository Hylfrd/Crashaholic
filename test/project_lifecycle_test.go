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

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

func TestBlockedChildIsLocal(t *testing.T) {
	turns := make(chan agent.LocalTurn, 10)
	stopped := make(chan struct{})
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		turns <- v
		if v.Role == "solver" {
			if strings.HasSuffix(v.Message, "missing") {
				return "", &agent.ResearchIncompleteError{Status: "blocked", Detail: "missing file"}
			}
			<-ctx.Done()
			close(stopped)
			return "", ctx.Err()
		}
		return "ok", nil
	})
	c, _, err := r.Import(project.Input{Name: "sample"})
	check(t, err)
	parent := receiveTurn(t, turns)
	_, err = r.Delegate(parent.ID, "solver", "independent")
	check(t, err)
	receiveTurn(t, turns)
	_, err = r.Delegate(parent.ID, "solver", "missing")
	check(t, err)
	receiveTurn(t, turns)
	next := receiveTurn(t, turns)
	if next.ID != parent.ID || !strings.Contains(next.Message, "missing file") {
		t.Fatal("child block did not reach parent")
	}
	var reason string
	check(t, r.P.DB.QueryRow("SELECT reason FROM challenge_control WHERE challenge_id=?", c.ID).Scan(&reason))
	if reason != "" {
		t.Fatal("child halted whole project")
	}
	select {
	case <-stopped:
		t.Fatal("cancelled unrelated member")
	default:
	}
}

func TestManualPlatformDelivery(t *testing.T) {
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var m struct {
			ID     int
			Method string
			Params struct {
				Name      string
				Arguments map[string]string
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
			result = `{"tools":[{"name":"get_challenge","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{"challenge_id":{"type":"string"}}}},{"name":"submit_flag","inputSchema":{"type":"object","properties":{"challenge_id":{},"flag":{}}}}]}`
		case "tools/call":
			switch m.Params.Name {
			case "get_challenge":
				result = `{"structuredContent":{"challenge":{"title":"fixture","id":"X"}}}`
			case "submit_flag":
				if m.Params.Arguments["challenge_id"] != "X" || m.Params.Arguments["flag"] != "sample" {
					t.Error("incorrect target or value")
				}
				sent.Add(1)
				result = `{"structuredContent":{"accepted":true}}`
			default:
				t.Error("unexpected method")
				return
			}
		default:
			t.Error("unexpected rpc")
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, m.ID, result)
	}))
	defer srv.Close()
	cfg, e := settings.Load(t.TempDir())
	check(t, e)
	cfg.Servers["fixture"] = contest.Config{URL: srv.URL}
	cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
	p, e := project.Create(cfg.Root, "manual", "manual")
	check(t, e)
	defer p.Close()
	c, _, e := p.Import(project.Input{Source: "manual", Name: "fixture"})
	check(t, e)
	s, e := p.NewSession(c.ID, "", "solver")
	check(t, e)
	f, _, e := p.ReportFlag(s.ID, "sample")
	check(t, e)
	check(t, p.SetFlagStatus(f.ID, "DELIVERED", "main inbox"))
	turns := make(chan agent.LocalTurn, 4)
	r, e := rt.Open(t.Context(), p, cfg, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		if v.Role == "main" {
			turns <- v
		}
		<-ctx.Done()
		return "", ctx.Err()
	})
	check(t, e)
	defer r.Close()
	wp := false
	check(t, r.Configure("fixture", "", "", &wp))
	_, e = r.SendFiles("main", "verify", nil)
	check(t, e)
	main := receiveTurn(t, turns)
	for _, tool := range main.Tools {
		if tool.Name() != "link_platform_challenge" {
			continue
		}
		call := func(external, flagID string, fail bool) {
			t.Helper()
			raw, _ := json.Marshal(map[string]string{"challenge_id": c.ID, "external_id": external, "flag_id": flagID})
			v, e := tool.Call(t.Context(), raw, nil)
			check(t, e)
			if v.IsError != fail {
				t.Fatal(v.Flatten())
			}
		}
		call("wrong", f.ID, true)
		call("X", "", true)
		if sent.Load() != 0 {
			t.Fatal("unbound record sent")
		}
		call("X", f.ID, false)
		deadline := time.Now().Add(4 * time.Second)
		for {
			flags, e := p.CurrentFlags()
			check(t, e)
			if len(flags) == 1 && flags[0].Status == "ACCEPTED" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("missing verdict", sent.Load())
			}
			time.Sleep(10 * time.Millisecond)
		}
		call("X", f.ID, false)
		if sent.Load() != 1 {
			t.Fatal("replayed submission")
		}
		return
	}
	t.Fatal("missing manual platform link")
}
