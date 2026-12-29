package runtime

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestExtensionSessionLifetime(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("stdio extensions require Linux")
	}
	const marker = "CTF_TEST_SESSION_CHILD"
	if os.Getenv(marker) == "child" {
		server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
		var n atomic.Int32
		server.AddTool(&mcp.Tool{Name: "next", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			text := strconv.Itoa(int(n.Add(1)))
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		})
		checkTest(t, server.Run(t.Context(), &mcp.StdioTransport{}))
		return
	}
	t.Setenv(marker, "child")
	exe, err := os.Executable()
	checkTest(t, err)
	c, err := settings.Load(t.TempDir())
	checkTest(t, err)
	p, err := project.Create(c.Root, "extensions", "manual")
	checkTest(t, err)
	defer p.Close()
	r, err := OpenPaused(t.Context(), p, c, nil)
	checkTest(t, err)
	defer r.Close()
	reg := settings.Tool{Kind: "MCP", Name: "counter", Path: exe, Args: []string{"-test.run=^TestExtensionSessionLifetime$"}, Allow: []string{"next"}, Exposure: "direct", Lifetime: "session", TokenEnv: marker}
	configure := func(tools ...settings.Tool) {
		t.Helper()
		c, err = settings.Update(c, "tools", func(next *settings.Config) error {
			next.Tools.List = tools
			return nil
		})
		checkTest(t, err)
	}
	a := project.Session{ID: "one", Role: "solver", WorkDir: t.TempDir()}
	b := project.Session{ID: "two", Role: "solver", WorkDir: t.TempDir()}
	run := func(s project.Session, want string) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var v agent.LocalTurn
		finish := r.attachExtensions(ctx, s, &v, "")
		defer finish()
		for _, tool := range v.Tools {
			if tool.Name() == "mcp__counter__next" {
				result, e := tool.Call(ctx, nil, nil)
				checkTest(t, e)
				if result.IsError || result.Flatten() != want {
					t.Fatalf("session %s got %q, want %q", s.ID, result.Flatten(), want)
				}
				return
			}
		}
		if want != "" {
			t.Fatalf("missing counter for session %s", s.ID)
		}
	}
	configure(reg)
	run(a, "1")
	run(b, "1")
	run(a, "2")
	checkTest(t, r.Stop(a.ID))
	run(a, "1")
	run(b, "2")
	a.WorkDir = t.TempDir()
	run(a, "1")
	reg.Args = append(reg.Args, "-test.count=1")
	configure(reg)
	run(a, "1")
	configure()
	run(a, "")
	configure(reg)
	run(a, "1")
	reg.Lifetime = "turn"
	configure(reg)
	run(a, "1")
	run(a, "1")
}

func TestExtensionIdleExpiryAndCancellation(t *testing.T) {
	r := &Runtime{ctx: t.Context()}
	s := project.Session{ID: "fixture", ChallengeID: "test"}
	for _, cancelled := range []bool{false, true} {
		life, stop := context.WithCancel(t.Context())
		turn, cancel := context.WithCancel(t.Context())
		ttl := 10 * time.Millisecond
		if cancelled {
			cancel()
			ttl = time.Hour
		}
		r.parkMCP(turn, s, sessionExtensions{"demo": {life: life, cancel: stop}}, ttl)
		cancel()
		select {
		case <-life.Done():
		case <-time.After(2 * time.Second):
			t.Fatalf("process left running after cancelled=%v", cancelled)
		}
		if slot := r.takeIdleMCP(s.ID); slot != nil {
			t.Fatal("expired process remained cached")
		}
	}
}
