package tui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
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
	for _, id := range []string{"relay/alpha", "relay/org/beta"} {
		model, ok := a.cfg.Models[id]
		if !ok || model.ProviderID != "relay" || model.Name != strings.TrimPrefix(id, "relay/") || model.Protocol != "" || !model.Stream || !model.Vision || model.Window != settings.DefaultWindowK {
			t.Fatalf("fetched model %s was not saved with defaults: %+v", id, model)
		}
	}
	if a.prefs.edit == nil || a.prefs.edit.label != "模型列表" || len(a.prefs.edit.options) != 2 {
		t.Fatalf("fetched list was not displayed: %+v", a.prefs.edit)
	}
	enter()
	if a.prefs.page != providerPage || a.prefs.edit != nil {
		t.Fatalf("displaying fetched models entered a model editor: %+v", a.prefs)
	}
	// The provider directory may go offline after a model has been saved.
	srv.Close()
	enter()
	select {
	case res := <-a.prefs.pending:
		a.modelResponse(res)
	case <-time.After(3 * time.Second):
		t.Fatal("offline directory did not return")
	}
	if len(a.cfg.Models) != 2 || a.note == "" {
		t.Fatalf("offline refresh changed fetched models: %+v note=%q", a.cfg.Models, a.note)
	}
	press(tcell.KeyRight)
	modelRow := 0
	for _, role := range roleNames {
		modelRow++ // heading
		if role == "gpt_helper" || role == "gemini_helper" {
			modelRow++ // enabled switch
		}
		a.prefs.row = modelRow
		modelRow += 3 // model, reasoning effort, context
		enter()
		typeText("beta")
		enter()
		if a.cfg.Agents[role].Model != "relay/org/beta" {
			t.Fatalf("missing %s: %s", role, a.note)
		}
	}
	// Solver is the fourth role (three preceding roles × four fields), so its
	// reasoning effort is field 14. New helper roles follow it in the same
	// ordinary role list and do not affect this direct position.
	a.prefs.row = 14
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

func TestHelperRoleEnabledSwitch(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fields := rolePreferences(cfg)
	index := -1
	for i, field := range fields {
		if field.label == "启用" {
			index = i
			break
		}
	}
	if index < 0 || fields[index].display != "开启" || fields[index].action == nil {
		t.Fatalf("missing helper switch: %+v", fields)
	}
	a := app{cfg: cfg}
	fields[index].action(&a)
	if a.cfg.Agents["gpt_helper"].IsEnabled() || !a.cfg.Agents["gemini_helper"].IsEnabled() || !strings.Contains(a.note, "已关闭") {
		t.Fatalf("switch changed wrong role: note=%q", a.note)
	}
	reloaded, err := settings.Load(cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Agents["gpt_helper"].IsEnabled() {
		t.Fatal("disabled helper switch was not persisted")
	}
}

func TestRoleModelOptionsIncludeEveryProvider(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["alpha"] = settings.Provider{Label: "Alpha", Protocol: "openai", BaseURL: "https://alpha.invalid/v1"}
	cfg.Providers["zeta"] = settings.Provider{Label: "Zeta", Protocol: "openai", BaseURL: "https://zeta.invalid/v1"}
	cfg.Models["alpha/model"] = settings.Model{ProviderID: "alpha", Name: "model-a"}
	cfg.Models["zeta/model"] = settings.Model{ProviderID: "zeta", Name: "model-z"}
	var model preference
	for _, field := range rolePreferences(cfg) {
		if field.label == "Model" {
			model = field
			break
		}
	}
	for _, want := range []string{"alpha/model", "zeta/model"} {
		if !slices.Contains(model.options, want) {
			t.Fatalf("role model options %v missing %s", model.options, want)
		}
	}
	if !strings.Contains(modelTitle(cfg, "alpha/model"), "Alpha") || !strings.Contains(modelTitle(cfg, "zeta/model"), "Zeta") {
		t.Fatalf("role model labels lost provider: %q / %q", modelTitle(cfg, "alpha/model"), modelTitle(cfg, "zeta/model"))
	}
}

func TestProviderBracketSwitchAndDelete(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "providers", func(c *settings.Config) error {
		c.Providers["alpha"] = settings.Provider{Label: "Alpha", Protocol: "openai", BaseURL: "https://alpha.invalid/v1"}
		c.Providers["zeta"] = settings.Provider{Label: "Zeta", Protocol: "openai", BaseURL: "https://zeta.invalid/v1"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "models", func(c *settings.Config) error {
		c.Models["zeta/model"] = settings.Model{ProviderID: "zeta", Name: "model"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.SaveCredential(cfg.Root, "zeta", cfg.Providers["zeta"].Endpoint(), "test-key"); err != nil {
		t.Fatal(err)
	}
	a := app{cfg: cfg, prefs: preferences{page: providerPage, profile: "alpha"}}
	a.configKey(tcell.NewEventKey(tcell.KeyRune, ']', 0))
	if a.prefs.profile != "zeta" {
		t.Fatalf("] selected %q", a.prefs.profile)
	}
	a.configKey(tcell.NewEventKey(tcell.KeyRune, '[', 0))
	if a.prefs.profile != "alpha" {
		t.Fatalf("[ selected %q", a.prefs.profile)
	}
	a.deleteProvider("zeta")
	if a.prefs.edit == nil {
		t.Fatal("provider delete did not ask for confirmation")
	}
	if err := a.prefs.edit.submit(&a, "确认删除"); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.cfg.Providers["zeta"]; ok {
		t.Fatal("provider was not deleted")
	}
	if _, ok := a.cfg.Models["zeta/model"]; ok {
		t.Fatal("provider models were not deleted with provider")
	}
	if key, err := settings.ReadCredential(cfg.Root, "zeta", cfg.Providers["zeta"].Endpoint()); err != nil || key != "" {
		t.Fatalf("provider credential survived delete: key=%q err=%v", key, err)
	}
}

func TestContestMCPDeleteRemovesCredential(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const endpoint = "https://contest.invalid/mcp"
	cfg, err = settings.Update(cfg, "mcp", func(c *settings.Config) error {
		c.Servers["fixture"] = contest.Config{URL: endpoint}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = cfg.SetContestToken("fixture", "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	a := app{cfg: cfg, prefs: preferences{page: 3, profile: "fixture"}}
	a.deleteContest("fixture")
	if a.prefs.edit == nil {
		t.Fatal("MCP delete did not ask for confirmation")
	}
	if err := a.prefs.edit.submit(&a, "确认删除"); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.cfg.Servers["fixture"]; ok {
		t.Fatal("contest MCP was not deleted")
	}
	if key, err := settings.ReadCredential(cfg.Root, "mcp-fixture", "contest|"+endpoint); err != nil || key != "" {
		t.Fatalf("contest credential survived delete: key=%q err=%v", key, err)
	}
}
