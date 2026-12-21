package tui

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestToolMenu(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(cfg.Root, "tools.toml")
	if err = os.WriteFile(file, []byte(`schema_version = 1
id = "samples"
roles = ["solver"]
[[capability]]
id = "text"
summary = "text"
commands = ["cat"]
`), 0600); err != nil {
		t.Fatal(err)
	}
	s := tcell.NewSimulationScreen("UTF-8")
	if err = s.Init(); err != nil {
		t.Fatal(err)
	}
	defer s.Fini()
	s.SetSize(80, 21)
	a := app{settings: true, screen: s, ctx: t.Context(), cfg: cfg}
	press := func(k tcell.Key) { a.key(tcell.NewEventKey(k, 0, 0)); a.draw() }
	enter := func() { press(tcell.KeyEnter) }
	down := func() { press(tcell.KeyDown) }
	typeIn := func(text string) {
		for _, r := range text {
			a.key(tcell.NewEventKey(tcell.KeyRune, r, 0))
		}
		a.draw()
	}
	press(tcell.KeyLeft)
	typeIn("t")
	if a.prefs.page != 3 || a.prefs.manager {
		t.Fatal("settings unexpectedly navigated to tools")
	}
	press(tcell.KeyEscape)
	typeIn("t")
	if !a.prefs.manager {
		t.Fatal("missing homepage tools action")
	}
	typeIn("n")
	enter()
	typeIn(file)
	enter()
	if len(a.cfg.Tools.ExtensionFiles) > 0 {
		t.Fatal("preview changed config")
	}
	down()
	enter()
	if len(a.toolList().lines) != 2 {
		t.Fatal("import failed", a.note)
	}
	down()
	typeIn(" ")
	typeIn("r")
	if a.prefs.row != 1 || !a.toolList().lines[1].entry.Disabled {
		t.Fatal("failed to disable a single item", a.note)
	}
	typeIn("n")
	down()
	enter()
	typeIn("example")
	enter()
	typeIn("hello")
	enter()
	typeIn("demo")
	enter()
	enter()
	if len(a.toolList().lines) != 4 {
		t.Fatal("manual add failed", a.note)
	}
	down()
	down()
	enter()
	if a.prefs.reader == nil {
		t.Fatal("manual tool missing its guide")
	}
	press(tcell.KeyEscape)
	typeIn("e")
	enter()
	enter()
	typeIn(" changed")
	enter()
	enter()
	if a.toolList().lines[3].entry.Description != "demo changed" {
		t.Fatal("manual edit failed", a.note)
	}
	typeIn("d")
	down()
	enter()
	if len(a.toolList().lines) != 2 {
		t.Fatal("manual remove failed", a.note)
	}
	press(tcell.KeyUp)
	typeIn("d")
	down()
	enter()
	if len(a.toolList().lines) != 0 || len(a.cfg.Tools.Disabled) != 0 {
		t.Fatal("did not remove reference", a.note)
	}
	if _, err = os.Stat(file); err != nil {
		t.Fatal("removed input file", err)
	}
	press(tcell.KeyEscape)
	typeIn("t")
	for _, cat := range []int{toolPacks, toolCLI, toolSkills, toolServers, toolEnvironment} {
		press(tcell.KeyRight)
		if a.prefs.category != cat {
			t.Fatalf("missing category %d", cat)
		}
	}
	enter()
	down()
	enter()
	typeIn("r")
	if !a.cfg.Tools.DisableShell || a.cfg.Tools.DisableMCP || a.cfg.Tools.DisableSkills {
		t.Fatal("environment controls changed an unrelated setting")
	}
	press(tcell.KeyEscape)
	if a.settings || a.prefs.manager {
		t.Fatal("expected homepage")
	}
}
