package tui

import (
	"github.com/Autumn-27/artex/internal/settings"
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
		a.prefs = preferences{page: providerPage, row: 1}
		a.draw()
		a.configKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		got := screen()
		for _, label := range []string{"Chat Completions", "Responses", "Anthropic"} {
			if !strings.Contains(got, label) {
				t.Fatal(got)
			}
		}
		if strings.Contains(got, "openai") || strings.Contains(got, "搜索") {
			t.Fatal(got)
		}
		a.prefs = preferences{page: 1, profile: "solver"}
		got = screen()
		if !strings.Contains(got, "Solver 设置") || !strings.Contains(got, "128K") {
			t.Fatal(got)
		}
		found := false
		for _, line := range strings.Split(got, "\n") {
			left, right, ok := strings.Cut(line, "│")
			if ok && strings.Contains(left, "Main") && strings.Contains(right, "模型") {
				found = true
			}
		}
		if !found {
			t.Fatal(got)
		}
	}
}
