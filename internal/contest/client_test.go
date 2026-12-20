package contest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

type object = map[string]any

type req struct {
	ID     int64
	Method string
	Params struct {
		Name      string
		Cursor    string
		Arguments object
	}
}

func tool(name, desc string, args ...string) Tool {
	props := object{}
	for _, a := range args {
		kind := "string"
		if a == "number" || a == "challenge_id" {
			kind = "integer"
		}
		props[a] = object{"type": kind}
	}
	return Tool{Name: name, Description: desc, InputSchema: object{"type": "object", "properties": props, "required": args}}
}

func mock(t *testing.T, cfg Config, respond func(req) any) *Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var m req
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Error(err)
			return
		}
		if m.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != "fixture" {
			t.Error("missing negotiated MCP session")
		}
		if cfg.TokenEnv != "" && r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("credential not sent")
		}
		var result any
		switch m.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "fixture")
			result = object{"protocolVersion": "2025-06-18"}
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		default:
			result = respond(m)
			if result == nil {
				w.WriteHeader(503)
				return
			}
		}
		raw, err := json.Marshal(object{"jsonrpc": "2.0", "id": m.ID, "result": result})
		if err != nil {
			t.Error(err)
			return
		}
		if m.Method == "tools/call" {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\ndata: %s\n\n", raw)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	t.Cleanup(s.Close)
	cfg.URL = s.URL
	c, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestSyncAndReceipt(t *testing.T) {
	t.Setenv("CONTEST_FIXTURE_TOKEN", "fixture-token")
	cfg := Config{TokenEnv: "CONTEST_FIXTURE_TOKEN", Mapping: map[string]Binding{
		"submit": {Tool: "send", Params: map[string]string{"id": "number", "flag": "response", "request_id": "tracking"}, Fixed: object{"group": "team"}},
	}}
	var attempted atomic.Int32
	c := mock(t, cfg, func(q req) any {
		if q.Method == "tools/list" {
			if q.Params.Cursor == "" {
				return object{"tools": []Tool{tool("a", "题目列表"), tool("get_challenge", "", "challenge_id"), tool("buy_hint", "purchase a free hint", "id")}, "nextCursor": "page-2"}
			}
			return object{"tools": []Tool{
				tool("get_free_hints", "", "id"), tool("send", "", "number", "response", "tracking", "group"), tool("submission_status", "", "request_id"),
			}}
		}
		args := q.Params.Arguments
		switch q.Params.Name {
		case "a":
			return object{"content": []any{object{"type": "text", "text": "[{\"id\":42,\"name\":\"demo\"}]"}}}
		case "get_challenge":
			if args["challenge_id"] != float64(42) {
				t.Error("integer id not coerced")
			}
			return object{"structuredContent": object{"statement": "fixture", "attachments": object{"attachment.txt": "SGk="}}}
		case "get_free_hints":
			return object{"structuredContent": object{"hints": []any{"free", object{"text": "paid", "cost": 1}}}}
		case "send":
			attempted.Add(1)
			if args["number"] != float64(42) || args["response"] != "example" || args["tracking"] != "r1" || args["group"] != "team" {
				t.Error("wrong arguments")
			}
			return nil
		case "submission_status":
			if args["request_id"] != "r1" {
				t.Error("wrong receipt id")
			}
			return object{"structuredContent": object{"status": "correct", "submission_id": "s1", "request_id": "r1"}}
		default:
			t.Error("unexpected tool call")
			return nil
		}
	})
	ctx := t.Context()
	d, err := c.Discover(ctx)
	if err != nil || len(d.Mapping) != 5 || attempted.Load() != 0 {
		t.Fatalf("discovery: %v %v", err, d.Issues)
	}
	challenges, err := c.Sync(ctx)
	if err != nil || len(challenges) != 1 {
		t.Fatalf("sync: %v", err)
	}
	got := challenges[0]
	if got.ID != "42" || got.Name != "demo" || got.Description != "fixture" || len(got.Hints) != 1 || got.Hints[0] != "free" || string(got.Attachments["attachment.txt"]) != "Hi" {
		t.Fatalf("wrong material: %+v", got)
	}
	receipt, err := c.Submit(ctx, "42", "example", "r1")
	if err == nil || receipt.Status != "unknown" {
		t.Fatal("lost response marked final")
	}
	receipt, err = c.Lookup(ctx, "42", "r1")
	if err != nil || receipt.Status != "accepted" || receipt.ID != "s1" || attempted.Load() != 1 {
		t.Fatalf("lookup %v: %+v", err, receipt)
	}
}

func TestAmbiguousOrUnsafeToolsAreNotCalled(t *testing.T) {
	c := mock(t, Config{}, func(q req) any {
		if q.Method != "tools/list" {
			t.Error("discovery must not invoke tools")
		}
		return object{"tools": []Tool{
			tool("submit_flag", "", "id", "flag"), tool("submit_answer", "", "challenge_id", "answer"),
			tool("pay", "付费购买免费提示", "id"), tool("get_problems", "", "unmapped"),
		}}
	})
	d, err := c.Discover(t.Context())
	if err != nil || len(d.Mapping) > 0 || !strings.Contains(d.Issues["submit"], "ambiguous") {
		t.Fatal(err, d.Issues)
	}
	if _, err := c.Submit(t.Context(), "1", "example", "req"); err == nil {
		t.Fatal("ambiguous submission")
	}
	if _, err := c.Sync(t.Context()); err == nil {
		t.Fatal("invalid list")
	}
}

func TestRejectUnrelatedReceiptsAndExternalAttachments(t *testing.T) {
	c := mock(t, Config{}, func(q req) any {
		if q.Method == "tools/list" {
			return object{"tools": []Tool{tool("list_challenges", ""), tool("submission_status", "", "request_id")}}
		}
		if q.Params.Name == "submission_status" {
			return object{"structuredContent": object{"request_id": "other", "status": "accepted"}}
		}
		return object{"structuredContent": object{"items": []any{object{"name": "a", "id": 1, "files": []any{object{"url": "https://invalid.example", "name": "archive"}}}}}}
	})
	if _, err := c.Sync(t.Context()); err == nil {
		t.Error("non-inline attachment accepted")
	}
	if r, err := c.Lookup(t.Context(), "1", "req"); err == nil || r.Status != "unknown" {
		t.Error("unrelated receipt accepted")
	}
}

func TestStdio(t *testing.T) {
	if os.Getenv("CONTEST_HELPER") == "test" {
		reader := bufio.NewScanner(os.Stdin)
		for reader.Scan() {
			var q req
			_ = json.Unmarshal(reader.Bytes(), &q)
			var response any
			switch q.Method {
			case "initialize":
				response = object{"protocolVersion": "2025-06-18"}
			case "notifications/initialized":
				continue
			case "tools/list":
				response = object{"tools": []Tool{tool("get_problems", "")}}
			default:
				response = object{"structuredContent": object{"problems": []any{object{"id": "xyz", "title": "stdio"}}}}
			}
			_ = json.NewEncoder(os.Stdout).Encode(object{"jsonrpc": "2.0", "id": q.ID, "result": response})
		}
		return
	}
	t.Setenv("CONTEST_HELPER", "test")
	c, err := Open(t.Context(), Config{Command: os.Args[0], Args: []string{"-test.run=^TestStdio$"}, TokenEnv: "CONTEST_HELPER"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rows, err := c.Sync(t.Context())
	if err != nil || len(rows) != 1 || rows[0].Name != "stdio" {
		t.Fatal(err, rows)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Sync(ctx); err == nil {
		t.Fatal("ignored cancellation")
	}
}
