package tui

import (
	"strings"
	"testing"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestDeepSeekSearchPreferences(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fields := searchPreferences(cfg)
	if len(fields) != 10 || !fields[0].heading || fields[0].label != "DeepSeek 文本搜索" || fields[1].label != "启用文本搜索" || fields[6].label != "Brave 图片搜索" || !fields[6].heading || fields[7].label != "启用图片搜索" || fields[8].label != "图片 API Key" || fields[9].label != "图片结果数量" {
		t.Fatalf("unexpected fields: %#v", fields)
	}
	a := &app{}
	if err := fields[3].submit(a, "ds-key"); err != nil {
		t.Fatal(err)
	}
	key, err := settings.ReadDeepSeekSearchKey(cfg.Root, cfg.Search.BaseURL)
	if err != nil || key != "ds-key" || a.note == "" {
		t.Fatal(key, err, a.note)
	}
	if err := fields[4].set(&cfg, "12"); err != nil || cfg.Search.Count != 12 {
		t.Fatal(err, cfg.Search.Count)
	}
	if err := fields[1].set(&cfg, "关闭"); err != nil || cfg.Search.TextEnabled {
		t.Fatal(err, cfg.Search.TextEnabled)
	}
	if err := fields[7].set(&cfg, "开启"); err != nil || !cfg.Search.ImageEnabled {
		t.Fatal(err, cfg.Search.ImageEnabled)
	}
	if err := fields[8].submit(a, "brave-key"); err != nil {
		t.Fatal(err)
	}
	key, err = settings.ReadBraveImageSearchKey(cfg.Root)
	if err != nil || key != "brave-key" {
		t.Fatal(key, err)
	}
}

func TestSearchSettingsSections(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := tcell.NewSimulationScreen("UTF-8")
	if err = s.Init(); err != nil {
		t.Fatal(err)
	}
	defer s.Fini()
	s.SetSize(72, 20)
	a := app{cfg: cfg, screen: s, settings: true, ctx: t.Context(), prefs: preferences{page: searchPage}}
	var out strings.Builder
	for page := 0; page < 2; page++ {
		a.draw()
		cells, _, _ := s.GetContents()
		for _, cell := range cells {
			out.WriteString(string(cell.Runes))
		}
		for range 6 {
			a.configKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
		}
	}
	got := out.String()
	for _, want := range []string{"网络搜索", "DeepSeek 文本搜索", "启用文本搜索", "Brave 图片搜索", "启用图片搜索"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
}
