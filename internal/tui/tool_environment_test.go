package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestToolEnvironmentNarrow(t *testing.T) {
	s := tcell.NewSimulationScreen("UTF-8")
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	defer s.Fini()
	s.SetSize(72, 20)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := &toolMenu{}
	for i := 0; i < 12; i++ {
		m.lines = append(m.lines, toolLine{entry: &settings.Extension{
			Capability: &settings.Capability{Commands: []string{self}},
		}})
	}
	m.lines = append(m.lines, toolLine{entry: &settings.Extension{
		Capability: &settings.Capability{Commands: []string{"disabled"}}, Disabled: true,
	}}, toolLine{entry: &settings.Extension{
		Key: "py", Capability: &settings.Capability{Modules: []string{"demo"}, Version: "2.7.9", Python: self},
	}}, toolLine{entry: &settings.Extension{
		Capability: &settings.Capability{Commands: []string{filepath.Join("distinctive-late-path", strings.Repeat("subdir", 8), "missing-tool")}},
	}})
	a := app{ctx: t.Context(), screen: s, settings: true, prefs: preferences{manager: true, category: toolEnvironment, tools: m}}
	view := func(key tcell.Key) string {
		a.environmentKey(tcell.NewEventKey(key, 0, 0))
		a.draw()
		var out strings.Builder
		for y := range a.h {
			for x := 0; x < a.w; {
				r, _, _, width := s.GetContent(x, y)
				out.WriteRune(r)
				x += max(1, width)
			}
			out.WriteByte('\n')
		}
		return out.String()
	}
	end := view(tcell.KeyEnd)
	for _, label := range []string{"工具管理", "14 / 14", "distinctive-late-path", "未找到", "Esc 主页"} {
		if !strings.Contains(end, label) {
			t.Fatalf("missing %q in %s", label, end)
		}
	}
	got := view(tcell.KeyUp)
	if !strings.Contains(got, "Py · demo") || !strings.Contains(got, "待检查") || !strings.Contains(got, "2.7.9") {
		t.Fatal(got)
	}
	m.found = map[string]settings.Availability{"py": {Found: []string{self + " import demo"}}}
	if checked := view(tcell.KeyEnd); strings.Contains(checked, "待检查") || strings.Contains(checked, "disabled") {
		t.Fatal(checked)
	}
}
