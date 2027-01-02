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

func TestContestTokenEnvironmentNameEditor(t *testing.T) {
	const envKey = "CTF_TEST_MCP_KEY"
	t.Setenv(envKey, "fixture-only-value")
	seen := make(chan string, 1)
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
		c.Servers["fixture"] = contest.Config{URL: srv.URL, TokenEnv: "OLD_MCP_TOKEN"}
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
	a := app{cfg: cfg, screen: screen, settings: true, prefs: preferences{page: 3, profile: "fixture", row: 3}}
	a.draw()
	a.key(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
	if a.prefs.edit == nil || a.prefs.edit.secret || a.prefs.edit.label != "Token变量名" {
		t.Fatalf("expected environment-name editor, got %+v", a.prefs.edit)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlA, 0, 0))
	for _, r := range envKey {
		a.key(tcell.NewEventKey(tcell.KeyRune, r, 0))
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
	loaded, err := settings.Load(cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Servers["fixture"].TokenEnv != envKey {
		t.Fatalf("TokenEnv=%q note=%q", loaded.Servers["fixture"].TokenEnv, a.note)
	}
	data, err := os.ReadFile(filepath.Join(cfg.Root, "config", "mcp.toml"))
	if err != nil || !strings.Contains(string(data), envKey) || strings.Contains(string(data), "fixture-only-value") {
		t.Fatalf("mcp.toml must contain only the environment variable name: %v %s", err, data)
	}
	client, err := loaded.OpenContest(t.Context(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	if got := <-seen; got != "Bearer fixture-only-value" {
		t.Fatalf("Authorization=%q", got)
	}
}
