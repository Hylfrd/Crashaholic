package tui

import (
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestDeepSeekSearchPreferences(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fields := searchPreferences(cfg)
	if len(fields) != 10 || !fields[0].heading || fields[0].label != "DeepSeek 文本搜索" || fields[1].label != "启用文本搜索" || fields[7].label != "DeepSeek 图片搜索" || !fields[7].heading || fields[8].label != "启用图片搜索" || fields[9].label != "图片结果数量" {
		t.Fatalf("unexpected fields: %#v", fields)
	}
	const envName = "CTF_TEST_SEARCH_KEY"
	t.Setenv(envName, "ds-key")
	if err := fields[3].set(&cfg, envName); err != nil {
		t.Fatal(err)
	}
	key, err := settings.ReadDeepSeekSearchKey(cfg.Search)
	if err != nil || key != "ds-key" || cfg.Search.APIKeyEnv != envName {
		t.Fatal(key, err, cfg.Search.APIKeyEnv)
	}
	if err := fields[5].set(&cfg, "12"); err != nil || cfg.Search.Count != 12 {
		t.Fatal(err, cfg.Search.Count)
	}
	if err := fields[1].set(&cfg, "关闭"); err != nil || cfg.Search.TextEnabled {
		t.Fatal(err, cfg.Search.TextEnabled)
	}
	if err := fields[8].set(&cfg, "开启"); err != nil || !cfg.Search.ImageEnabled {
		t.Fatal(err, cfg.Search.ImageEnabled)
	}
	if err := fields[9].set(&cfg, "30"); err != nil || cfg.Search.ImageCount != 30 {
		t.Fatal(err, cfg.Search.ImageCount)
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
	for _, row := range []int{0, 7} {
		a.prefs.row = row
		a.draw()
		for y := 0; y < a.h; y++ {
			for x := 0; x < a.w; {
				r, _, _, width := s.GetContent(x, y)
				out.WriteRune(r)
				x += max(1, width)
			}
			out.WriteByte('\n')
		}
	}
	got := out.String()
	for _, want := range []string{"网络搜索", "DeepSeek 文本搜索", "启用文本搜索", "DeepSeek 图片搜索", "启用图片搜索"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
}
