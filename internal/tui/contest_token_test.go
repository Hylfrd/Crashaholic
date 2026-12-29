package tui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestContestTokenEditor(t *testing.T) {
	const token = "fixture-only-value"
	const envKey = "CTF_TEST_MCP_KEY"
	t.Setenv(envKey, "old-test-value")
	seen := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     int
			Method string
		}
		if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
			t.Error(err)
			return
		}
		if rpc.Method != "initialize" {
			w.WriteHeader(202)
			return
		}
		seen <- r.Header.Get("Authorization")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]string{"protocolVersion": "2025-06-18"}})
	}))
	defer srv.Close()
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "mcp", func(c *settings.Config) error {
		c.Servers["fixture"] = contest.Config{URL: srv.URL, TokenEnv: envKey}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err = screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(95, 32)
	a := app{cfg: cfg, screen: screen, settings: true, prefs: preferences{page: 3, profile: "fixture", row: 1}}
	enter := func() { a.key(tcell.NewEventKey(tcell.KeyEnter, 0, 0)) }
	a.draw()
	enter()
	if a.prefs.edit == nil || !a.prefs.edit.secret || a.prefs.edit.label != "Token" {
		t.Fatal("expected direct masked token editor")
	}
	a.draft.insert([]rune("Bearer " + token))
	a.draw()
	var text strings.Builder
	for y := range a.h {
		for x := range a.w {
			r, _, _, _ := screen.GetContent(x, y)
			text.WriteRune(r)
		}
	}
	if strings.Contains(text.String(), token) || strings.Contains(text.String(), envKey) || !strings.Contains(text.String(), "•••") {
		t.Fatal("token was not masked")
	}
	enter()
	if a.prefs.edit != nil || len(a.draft.text) != 0 {
		t.Fatal("save failed or draft retained")
	}
	data, err := os.ReadFile(filepath.Join(cfg.Root, "config", "mcp.toml"))
	if err != nil || strings.Contains(string(data), token) || strings.Contains(string(data), envKey) {
		t.Fatal("credential or old reference in mcp.toml")
	}
	checkAuth := func(want string) {
		c, e := settings.Load(cfg.Root)
		if e != nil {
			t.Fatal(e)
		}
		client, e := c.OpenContest(t.Context(), "fixture")
		if e != nil {
			t.Fatal(e)
		}
		client.Close()
		if <-seen != want {
			t.Fatal("incorrect Authorization header")
		}
	}
	checkAuth("Bearer " + token)
	enter()
	if len(a.draft.text) != 0 {
		t.Fatal("stored token loaded into editor")
	}
	enter()
	checkAuth("")
}
