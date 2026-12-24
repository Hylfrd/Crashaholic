package tui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestSettingsProviderFlow(t *testing.T) {
	cfg, e := settings.Load(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer dummy-value" {
			http.Error(w, "bad request", 400)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"alpha"},{"id":"org/beta"}]}`)
	}))
	defer srv.Close()
	s := tcell.NewSimulationScreen("UTF-8")
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	defer s.Fini()
	s.SetSize(84, 24)
	a := app{cfg: cfg, screen: s, settings: true, ctx: t.Context()}
	a.draw()
	press := func(k tcell.Key) { a.key(tcell.NewEventKey(k, 0, 0)); a.draw() }
	typeText := func(text string) {
		for _, c := range text {
			a.key(tcell.NewEventKey(tcell.KeyRune, c, 0))
		}
		a.draw()
	}
	enter := func() { press(tcell.KeyEnter) }
	press(tcell.KeyRight)
	typeText("n")
	press(tcell.KeyUp)
	enter()
	typeText("relay " + srv.URL + "/v1")
	enter()
	if a.prefs.profile != "relay" {
		t.Fatalf("new provider: %s", a.note)
	}
	enter()
	typeText("dummy-value")
	contents, _, _ := s.GetContents()
	var visible strings.Builder
	for _, v := range contents {
		visible.WriteString(string(v.Runes))
	}
	if strings.Contains(visible.String(), "dummy-value") || !strings.Contains(visible.String(), "•••") {
		t.Fatal("expected masked key")
	}
	enter()
	press(tcell.KeyDown)
	enter()
	select {
	case res := <-a.prefs.pending:
		a.modelResponse(res)
	case <-time.After(3 * time.Second):
		t.Fatalf("missing model response %s", a.note)
	}
	typeText("beta")
	enter()
	if a.prefs.profile != "relay/org/beta" {
		t.Fatalf("model not selected: %s", a.note)
	}
	// The provider directory may go offline after a model has been saved.
	srv.Close()
	press(tcell.KeyEscape)
	for range 4 {
		press(tcell.KeyDown)
	}
	enter()
	select {
	case res := <-a.prefs.pending:
		a.modelResponse(res)
	case <-time.After(3 * time.Second):
		t.Fatal("offline directory did not return")
	}
	if a.prefs.edit == nil || string(a.draft.text) != "org/beta" {
		t.Fatalf("saved model unavailable: %s", a.note)
	}
	enter()
	press(tcell.KeyRight)
	for i, role := range roleNames {
		if i > 0 {
			for range 3 {
				press(tcell.KeyDown)
			}
		}
		enter()
		typeText("beta")
		enter()
		if a.cfg.Agents[role].Model != "relay/org/beta" {
			t.Fatalf("missing %s: %s", role, a.note)
		}
	}
	// Move back from Writeup's model to Solver's reasoning effort.
	for range 2 {
		press(tcell.KeyUp)
	}
	enter()
	press(tcell.KeyUp)
	press(tcell.KeyUp)
	enter()
	press(tcell.KeyDown)
	enter()
	press(tcell.KeyCtrlA)
	typeText("96K")
	enter()
	next, err := settings.Load(cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	for role := range next.Agents {
		m, e := next.Model(role)
		if e != nil || m.APIKey != "dummy-value" || m.BaseURL != srv.URL+"/v1" || m.Model != "org/beta" || m.ThinkingType != "enabled" {
			t.Fatalf("bad binding for %s, %v", role, e)
		}
		if role == "solver" {
			if m.ReasoningEffort != "high" || m.CompactionWindow() != 96000 {
				t.Fatalf("wrong role settings: %+v (%s)", next.Agents[role], a.note)
			}
		} else if m.ReasoningEffort != "max" || m.CompactionWindow() != 256000 {
			t.Fatalf("unexpected change to %s", role)
		}
		if !next.Models[next.Agents[role].Model].Vision {
			t.Fatal("image input disabled")
		}
	}
	for _, name := range []string{"models", "agents", "providers"} {
		data, err := os.ReadFile(filepath.Join(cfg.Root, "config", name+".toml"))
		if err != nil || strings.Contains(string(data), "dummy-value") {
			t.Fatal("credentials in shared config or missing file")
		}
	}
	_, err = settings.Update(next, "models", func(c *settings.Config) error { delete(c.Models, "relay/org/beta"); return nil })
	if err == nil {
		t.Fatal("deleted a role's model")
	}
	_, err = settings.Update(next, "providers", func(c *settings.Config) error { delete(c.Providers, "relay"); return nil })
	if err == nil {
		t.Fatal("deleted an active provider")
	}
}
