package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestSettingsShowsMCPAPISDKAsSeparateTabs(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "api", func(next *settings.Config) error {
		next.APIs["bench"] = settings.APIConfig{Endpoint: "https://benchmark.example"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "sdk", func(next *settings.Config) error {
		next.SDKs["local"] = settings.SDKConfig{Python: "python3", Endpoint: "https://benchmark.example"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(140, 24)
	a := app{ctx: t.Context(), cfg: cfg, settings: true, prefs: preferences{page: 0}, screen: screen}
	text := func() string {
		t.Helper()
		a.draw()
		var out strings.Builder
		for y := range a.h {
			for x := 0; x < a.w; {
				r, _, _, width := screen.GetContent(x, y)
				out.WriteRune(r)
				x += max(1, width)
			}
			out.WriteByte('\n')
		}
		return out.String()
	}
	got := text()
	for _, want := range []string{"比赛 MCP", "比赛 API", "比赛 SDK"} {
		if !strings.Contains(got, want) {
			t.Fatalf("settings missing tab %q:\n%s", want, got)
		}
	}
	a.prefs = preferences{page: apiPage}
	got = text()
	for _, want := range []string{"bench", "地址", "Token", "验证连接"} {
		if !strings.Contains(got, want) {
			t.Fatalf("API settings missing %q:\n%s", want, got)
		}
	}
	a.prefs = preferences{page: sdkPage}
	got = text()
	for _, want := range []string{"local", "Python", "Base URL", "跳过 VPN 检查", "Token", "验证连接"} {
		if !strings.Contains(got, want) {
			t.Fatalf("SDK settings missing %q:\n%s", want, got)
		}
	}
}

func TestEmptyAPISDKPagesDoNotShowExplanations(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(140, 24)
	render := func(a *app) string {
		t.Helper()
		a.draw()
		var out strings.Builder
		for y := range a.h {
			for x := 0; x < a.w; {
				r, _, _, width := screen.GetContent(x, y)
				out.WriteRune(r)
				x += max(1, width)
			}
			out.WriteByte('\n')
		}
		return out.String()
	}
	for _, page := range []int{apiPage, sdkPage} {
		a := app{ctx: t.Context(), cfg: cfg, settings: true, prefs: preferences{page: page}, screen: screen}
		got := render(&a)
		for _, unwanted := range []string{"地址与 Token 分开保存", "使用本机 Python 环境"} {
			if strings.Contains(got, unwanted) {
				t.Fatalf("page %d still contains explanatory text %q:\n%s", page, unwanted, got)
			}
		}
		a.key(tcell.NewEventKey(tcell.KeyRune, 'N', 0))
		got = render(&a)
		if strings.Contains(got, "输入 名称 地址") {
			t.Fatalf("page %d add dialog still contains input prose:\n%s", page, got)
		}
	}
}

func TestCompetitionAPISettingsCanAddProfile(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(140, 24)
	a := app{ctx: t.Context(), cfg: cfg, settings: true, prefs: preferences{page: apiPage}, screen: screen}
	a.key(tcell.NewEventKey(tcell.KeyRune, 'N', 0))
	for _, r := range "newapi https://new.example" {
		a.key(tcell.NewEventKey(tcell.KeyRune, r, 0))
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
	if a.prefs.profile != "newapi" || a.cfg.APIs["newapi"].Endpoint != "https://new.example" {
		t.Fatalf("API profile was not added: profile=%q apis=%+v note=%q", a.prefs.profile, a.cfg.APIs, a.note)
	}
}

func TestAutomaticProjectAccessCatalogIncludesAllThreeKinds(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["mcp"] = contest.Config{URL: "https://mcp.example/mcp"}
	cfg.APIs["api"] = settings.APIConfig{Endpoint: "https://api.example"}
	cfg.SDKs["sdk"] = settings.SDKConfig{Python: "python3", Endpoint: "https://sdk.example"}
	keys := cfg.PlatformKeys()
	for _, want := range []string{"mcp", "api:api", "sdk:sdk"} {
		found := false
		for _, key := range keys {
			found = found || key == want
		}
		if !found {
			t.Fatalf("project access keys=%v missing %q", keys, want)
		}
	}
	for key, want := range map[string]string{
		"mcp": "MCP · mcp", "api:api": "API · api", "sdk:sdk": "SDK · sdk",
	} {
		if got := settings.PlatformLabel(key); got != want {
			t.Fatalf("platform label %q=%q want %q", key, got, want)
		}
	}
}

func TestAutomaticProjectPanelDisplaysAPISDKSelection(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["mcp"] = contest.Config{URL: "https://mcp.example/mcp"}
	cfg.APIs["api"] = settings.APIConfig{Endpoint: "https://api.example"}
	cfg.SDKs["sdk"] = settings.SDKConfig{Python: "python3", Endpoint: "https://sdk.example"}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(120, 30)
	options := runtime.Options{Zone: "Asia/Shanghai", Server: "api:api"}
	panel := &projectPanel{
		before: options, next: options, mode: "auto", zone: time.UTC, row: projectServer,
		servers: append([]string{""}, cfg.PlatformKeys()...),
	}
	a := app{screen: screen, cfg: cfg, board: board{Name: "auto", Mode: "auto", Options: options}, panelOptions: panel}
	a.w, a.h = screen.Size()
	a.drawProjectPanel()
	var text strings.Builder
	for y := range a.h {
		for x := 0; x < a.w; {
			r, _, _, width := screen.GetContent(x, y)
			text.WriteRune(r)
			x += max(1, width)
		}
		text.WriteByte('\n')
	}
	for _, want := range []string{"比赛接入", "API · api"} {
		if !strings.Contains(text.String(), want) {
			t.Fatalf("automatic project access missing %q:\n%s", want, text.String())
		}
	}
	if strings.Contains(text.String(), "项目 MCP") {
		t.Fatalf("project panel still exposes old MCP-only label:\n%s", text.String())
	}
}
