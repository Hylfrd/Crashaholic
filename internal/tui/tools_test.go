package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestToolMenu(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cfg.Root, "config", "SKILL.md")
	if err = os.WriteFile(path, []byte("---\nname: sample\ndescription: Sample\n---\nSample instructions."), 0600); err != nil {
		t.Fatal(err)
	}
	s := tcell.NewSimulationScreen("UTF-8")
	if err = s.Init(); err != nil {
		t.Fatal(err)
	}
	defer s.Fini()
	s.SetSize(72, 20)
	a := app{ctx: t.Context(), cfg: cfg, screen: s}
	key := func(k tcell.Key, r rune) { a.key(tcell.NewEventKey(k, r, 0)); a.draw() }
	press := func(k tcell.Key) { key(k, 0) }
	write := func(str string) {
		for _, r := range str {
			key(tcell.KeyRune, r)
		}
	}
	ui := func() string {
		var b strings.Builder
		for y := 0; y < 19; y++ {
			for x := 0; x < 72; {
				r, _, _, w := s.GetContent(x, y)
				b.WriteRune(r)
				x += max(1, w)
			}
		}
		return b.String()
	}
	write("s")
	press(tcell.KeyLeft)
	write("t")
	if a.prefs.manager || strings.Contains(ui(), "工具管理") {
		t.Fatal("tool manager leaked into settings")
	}
	press(tcell.KeyEscape)
	write("t")
	for _, bad := range []string{"工具包", "命令与库", "工具 MCP", "检查", "启停", "重载", "Esc", "Enter", "添加工具"} {
		if strings.Contains(ui(), bad) {
			t.Fatal("unexpected list label", bad)
		}
	}
	write("n")
	press(tcell.KeyDown)
	press(tcell.KeyEnter)
	write("sample")
	press(tcell.KeyEnter)
	press(tcell.KeyDown)
	press(tcell.KeyEnter)
	write("demo")
	press(tcell.KeyEnter)
	press(tcell.KeyCtrlS)
	if a.prefs.form != nil || a.toolCount() != 1 || strings.Contains(ui(), "+Skill") {
		t.Fatal("plain tool", a.note)
	}
	press(tcell.KeyEnter)
	press(tcell.KeyEnd)
	press(tcell.KeyRight)
	press(tcell.KeyEnd)
	press(tcell.KeyEnter)
	write("SKILL.md")
	press(tcell.KeyEnter)
	press(tcell.KeyCtrlS)
	if !strings.Contains(ui(), "CLI+Skill") {
		t.Fatal("bound tool", a.note)
	}
	press(tcell.KeyRight)
	if a.toolCount() != 0 {
		t.Fatal("bound help leaked into Skills")
	}
	press(tcell.KeyRight)
	if a.prefs.paths != nil || strings.Contains(ui(), "自动检测") || !strings.Contains(ui(), "Shell") || !strings.Contains(ui(), "Python") {
		t.Fatal("bad environment screen", ui())
	}
	write("D")
	if len(a.prefs.paths) != len(settings.RuntimeCommands) || strings.Contains(ui(), "未找到 ·") {
		t.Fatal("manual environment detection", ui())
	}
	press(tcell.KeyEnter)
	if a.prefs.edit == nil || len(a.prefs.edit.options) < 2 {
		t.Fatal("missing shell picker", a.note)
	}
	if len(a.prefs.edit.options) > 2 {
		detected := a.prefs.edit.options[1]
		press(tcell.KeyDown)
		press(tcell.KeyEnter)
		if a.cfg.Tools.Command("shell") != detected || a.cfg.Tools.Environment["shell"] != detected {
			t.Fatal("selected shell not applied", a.note)
		}
	} else {
		press(tcell.KeyEscape)
	}
	press(tcell.KeyDown)
	press(tcell.KeyEnter)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	write(exe)
	press(tcell.KeyEnter)
	if a.cfg.Tools.Command("python3") != exe {
		t.Fatal("environment path", a.note)
	}
	press(tcell.KeyRight)
	write("d")
	press(tcell.KeyDown)
	press(tcell.KeyEnter)
	saved, err := settings.Load(cfg.Root)
	if err != nil || len(saved.Tools.List) != 0 || saved.Tools.Command("python3") != exe {
		t.Fatal("delete or persistence", a.note, err)
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatal("removed Skill file", err)
	}
	press(tcell.KeyEscape)
	if a.settings || a.prefs.manager {
		t.Fatal("expected homepage")
	}
}
