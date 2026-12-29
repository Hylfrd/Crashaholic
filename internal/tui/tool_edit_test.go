package tui

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestToolFormDraft(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(72, 20)
	a := app{ctx: t.Context(), screen: screen, settings: true, prefs: preferences{manager: true}}
	original := settings.Tool{
		Kind: "MCP", Name: "docs", Path: "/opt/app/bin/docs", Exposure: "direct", Lifetime: "session",
		Args: []string{"run", "arg with spaces"}, Allow: []string{"read", "count"}, TokenEnv: "DOCS_KEY",
		Guide: "/opt/" + strings.Repeat("手册/", 20) + "SKILL.md",
	}
	a.cfg.Tools.List = []settings.Tool{original}
	a.editTool(0)
	a.draw()
	press := func(k tcell.Key) { a.key(tcell.NewEventKey(k, 0, 0)); a.draw() }
	draft := func() settings.Tool {
		t.Helper()
		v, err := a.prefs.form.tool()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	press(tcell.KeyEnd)
	press(tcell.KeyEnter)
	if string(a.draft.text) != original.Guide {
		t.Fatal("long skill path was truncated in the field editor")
	}
	press(tcell.KeyEscape)
	press(tcell.KeyUp)
	press(tcell.KeyLeft)
	if draft().Guide != "" {
		t.Fatal("unbinding retained the guide")
	}
	press(tcell.KeyRight)
	press(tcell.KeyHome)
	press(tcell.KeyLeft)
	python := draft()
	if python.Kind != "Python" || python.Path != "" || python.Args != nil || python.Allow != nil || python.TokenEnv != "" || python.Exposure != "" || python.Lifetime != "" {
		t.Fatalf("service-only settings leaked into Python: %+v", python)
	}
	press(tcell.KeyRight)
	if !reflect.DeepEqual(draft(), original) {
		t.Fatal("switching back lost original settings")
	}
	press(tcell.KeyDown)
	press(tcell.KeyEnter)
	a.key(tcell.NewEventKey(tcell.KeyRune, 'x', 0))
	press(tcell.KeyEnter)
	if draft().Name != "docsx" {
		t.Fatal("field did not update the draft")
	}
	press(tcell.KeyEscape)
	if a.prefs.form != nil || !reflect.DeepEqual(a.cfg.Tools.List[0], original) {
		t.Fatal("cancelled draft changed the registry")
	}
}

func TestToolFormServiceInputs(t *testing.T) {
	f := toolForm{kind: "MCP", bind: "否", service: "docs", allow: "inspect, list", lifetime: "session", args: `["arg", null]`}
	if _, err := f.tool(); err == nil {
		t.Fatal("null is not an argument string")
	}
	f.service = "https://example.invalid/tools"
	remote, err := f.tool()
	if err != nil || remote.Args != nil || remote.Lifetime != "" || !reflect.DeepEqual(remote.Allow, []string{"inspect", "list"}) {
		t.Fatalf("hidden local arguments leaked into remote service: %+v, %v", remote, err)
	}
	f.bind = "是"
	if _, err := f.tool(); err == nil {
		t.Fatal("enabled guide without a file was silently dropped")
	}
}
