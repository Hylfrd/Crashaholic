package tui

import (
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
	"strings"
	"testing"
)

func TestSettingsLayout(t *testing.T) {
	c, e := settings.Load(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	c.Providers["sub2api"] = settings.Provider{Label: "Sub2API", Protocol: "openai", BaseURL: "https://example.invalid/v1"}
	c.Providers["zsecond"] = settings.Provider{Label: "Second", Protocol: "openai", BaseURL: "https://example.invalid/v2"}
	s := tcell.NewSimulationScreen("UTF-8")
	if e = s.Init(); e != nil {
		t.Fatal(e)
	}
	defer s.Fini()
	a := app{cfg: c, screen: s, settings: true, ctx: t.Context()}
	screen := func() string {
		a.draw()
		w, h := s.Size()
		var out strings.Builder
		for y := 0; y < h; y++ {
			for x := 0; x < w; {
				r, _, _, width := s.GetContent(x, y)
				out.WriteRune(r)
				x += max(1, width)
			}
			out.WriteByte('\n')
		}
		return out.String()
	}
	for _, w := range []int{72, 110} {
		s.SetSize(w, 20)
		a.prefs = preferences{}
		if got := screen(); !strings.Contains(got, "连接代理") || strings.Contains(got, "N 新增") {
			t.Fatal(got)
		}
		a.prefs = preferences{manager: true, category: toolEnvironment}
		a.configKey(tcell.NewEventKey(tcell.KeyEnd, 0, 0))
		if got := screen(); !strings.Contains(got, "SQLite") || !strings.Contains(got, "D 自动检测") || a.prefs.paths != nil {
			t.Fatal(got)
		}
		a.configKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		if got := screen(); a.prefs.edit == nil || a.prefs.edit.label != "SQLite" {
			t.Fatal(got)
		}
		a.configKey(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
		a.prefs = preferences{page: providerPage, row: 1}
		if got := screen(); strings.Contains(got, "密钥变量") || strings.Contains(got, "切换提供商") || strings.Contains(got, "添加提供商") || !strings.Contains(got, "[ ] 切换 提供商") || !strings.Contains(got, "N 新增") || !strings.Contains(got, "Del 删除") {
			t.Fatal(got)
		}
		a.configKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		got := screen()
		for _, label := range []string{"Chat Completions", "Responses", "Anthropic"} {
			if !strings.Contains(got, label) {
				t.Fatal(got)
			}
		}
		if strings.Contains(got, "openai") {
			t.Fatal(got)
		}
		a.prefs = preferences{page: 1}
		got = screen()
		if !strings.Contains(got, "Main") || !strings.Contains(got, "Triage") || !strings.Contains(got, "256K") || !strings.Contains(got, "Reasoning Effort") || !strings.Contains(got, "max") {
			t.Fatal(got)
		}
		for range 19 {
			a.configKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
		}
		if got = screen(); !strings.Contains(got, "GPT Helper") || !strings.Contains(got, "Gemini Helper") || strings.Contains(got, "Max Turns") || strings.Contains(got, "Tab 切换") {
			t.Fatal(got)
		}
	}
}
