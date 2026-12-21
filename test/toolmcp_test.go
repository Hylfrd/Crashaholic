package test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/toolmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The restricted method appears on page one. A dotted wire name on page two
// requires a safe model alias and must still arrive at the server unchanged.
func TestToolMCPHTTP(t *testing.T) {
	const token = "local-test-credential"
	t.Setenv("CTF_TEST_TOOL_TOKEN", token)
	callCtx, cancelCall := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancelCall()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("missing configured credential")
			w.WriteHeader(403)
			return
		}
		var msg struct {
			ID     int
			Method string
			Params struct {
				Cursor, Name string
				Arguments    json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var result string
		switch msg.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}`
		case "notifications/initialized", "notifications/cancelled":
			w.WriteHeader(202)
			return
		case "tools/list":
			if msg.Params.Cursor == "" {
				result = `{"tools":[{"name":"restricted","inputSchema":{"type":"object"}}],"nextCursor":"page-2"}`
			} else {
				if msg.Params.Cursor != "page-2" {
					t.Error("wrong cursor")
				}
				result = `{"tools":[{"name":"document.count","description":"count pages","inputSchema":{"type":"object","required":["pages"],"properties":{"pages":{"type":"array","items":{"type":"integer","minimum":1}}}},"outputSchema":{"type":"object","required":["count"],"properties":{"count":{"type":"integer"}}}}]}`
			}
		case "tools/call":
			if msg.Params.Name != "document.count" || !strings.Contains(string(msg.Params.Arguments), "9007199254740993") {
				t.Error("wire method or arguments changed")
			}
			switch calls.Add(1) {
			case 1:
				result = `{"content":[{"type":"text","text":"redundant"}],"structuredContent":{"count":1}}`
			case 2:
				result = `{"isError":true,"content":[{"type":"text","text":"page missing"}]}`
			case 3:
				result = `{"content":[],"structuredContent":{"count":"invalid"}}`
			case 5:
				cancelCall()
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					t.Error("HTTP request left running after cancellation")
				}
				return
			default:
				w.WriteHeader(503)
				return
			}
		default:
			t.Errorf("unexpected MCP method %s", msg.Method)
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, msg.ID, result)
	}))
	defer srv.Close()
	cfg := toolmcp.Server{Name: "docs", URL: srv.URL, Allow: []string{"document.count"}, Roles: []string{"solver"}, TokenEnv: "CTF_TEST_TOOL_TOKEN"}
	tools, closeTools, err := toolmcp.Open(t.Context(), cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTools()
	if len(tools) != 1 || !strings.HasPrefix(tools[0].Name(), "mcp__docs__document_count_") {
		t.Fatal("incorrect tool exposure")
	}
	invoke := func(input string, wantErr bool, want string) {
		t.Helper()
		res, err := tools[0].Call(t.Context(), json.RawMessage(input), nil)
		if err != nil || res.IsError != wantErr || !strings.Contains(res.Flatten(), want) || strings.Contains(res.Flatten(), "redundant") {
			t.Fatalf("result=%q failure=%t err=%v", res.Flatten(), res.IsError, err)
		}
	}
	invoke(`{"pages":[0]}`, true, "input schema")
	const valid = `{"pages":[9007199254740993]}`
	invoke(valid, false, `{"count":1}`)
	invoke(valid, true, "page missing")
	invoke(valid, true, "output schema")
	invoke(valid, true, "unknown")
	if _, err := tools[0].Call(callCtx, json.RawMessage(valid), nil); !errors.Is(err, context.Canceled) {
		t.Errorf("expected canceled MCP call, got %v", err)
	}
	if calls.Load() != 5 {
		t.Fatalf("expected five calls, got %d", calls.Load())
	}
}

// The packaged Linux test binary is itself a stdio server in the subprocess.
func TestToolMCPStdio(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("workspace commands require Linux")
	}
	if os.Getenv("CTF_TEST_MCP_CHILD") == "stdio-fixture" {
		server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
		server.AddTool(&mcp.Tool{Name: "cwd", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			wd, err := os.Getwd()
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: wd}}}, err
		})
		if err := server.Run(t.Context(), &mcp.StdioTransport{}); err != nil {
			t.Fatal(err)
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := toolmcp.Server{Name: "docs", Command: self, Args: []string{"-test.run=^TestToolMCPStdio$"}, Roles: []string{"solver"}, Allow: []string{"cwd"}, TokenEnv: "CTF_TEST_MCP_CHILD"}
	t.Setenv(cfg.TokenEnv, "stdio-fixture")
	tools, closeTools, err := toolmcp.Open(t.Context(), cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTools()
	res, err := tools[0].Call(t.Context(), nil, nil)
	if err != nil || res.IsError || res.Flatten() != dir {
		t.Fatalf("working directory: %q, err=%v", res.Flatten(), err)
	}
}
