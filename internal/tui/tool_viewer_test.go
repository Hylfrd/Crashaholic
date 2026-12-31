package tui

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/environment"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func viewerText(t *testing.T, screen tcell.SimulationScreen, width, height int) string {
	t.Helper()
	var text strings.Builder
	for y := 0; y < height; y++ {
		for x := 0; x < width; {
			r, _, _, w := screen.GetContent(x, y)
			text.WriteRune(r)
			x += max(1, w)
		}
		text.WriteByte('\n')
	}
	return text.String()
}

func TestToolsViewerShowsRegisteredSkillsAndFixedEnvironmentReadOnly(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "tools.toml")
	configBefore := []byte("sentinel configuration\n")
	if err := os.WriteFile(configPath, configBefore, 0600); err != nil {
		t.Fatal(err)
	}
	guidePath := filepath.Join(configDir, "SKILL.md")
	guide := "---\nname: web-helper\ndescription: Browse challenge pages\n---\nUse the registered browser.\n"
	if err := os.WriteFile(guidePath, []byte(guide), 0600); err != nil {
		t.Fatal(err)
	}
	runtime := &environment.Runtime{
		Dir:      "/fixed/runtime",
		DataRoot: "/fixed/data",
		AppRoot:  "/fixed/data/app",
		Platform: "ubuntu-24.04-amd64",
		Shell:    "/fixed/sentinel-shell",
		Python:   "/fixed/sentinel-python",
		Launcher: "/fixed/sentinel-launcher",
		Sandbox:  true,
		Path:     []string{"/fixed/bin", "/fixed/tools"},
	}
	cfg := settings.Config{Root: root, Tools: settings.Tools{
		Runtime: runtime,
		List: []settings.Tool{
			{Kind: "CLI", Name: "media", Path: "ffmpeg", Summary: "Inspect media"},
			{Kind: "CLI", Name: "browser", Path: "agent-browser", Guide: guidePath},
		},
		Manuals: []string{guidePath},
	}}
	cfgBefore := cfg
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(90, 24)
	a := app{ctx: t.Context(), cfg: cfg, screen: screen}
	key := func(k tcell.Key, r rune) {
		a.key(tcell.NewEventKey(k, r, 0))
		a.draw()
	}
	key(tcell.KeyRune, 't')
	text := viewerText(t, screen, 90, 24)
	for _, want := range []string{"工具与环境", "只读", "工具列表", "Skills", "环境", "CLI", "media", "Inspect media", "CLI+Skill"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"添加", "编辑", "删除", "自动检测", "保存", "Enter 编辑", "N 新增", "Del 删除"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("read-only viewer contains %q:\n%s", unwanted, text)
		}
	}
	key(tcell.KeyRight, 0)
	text = viewerText(t, screen, 90, 24)
	for _, want := range []string{"通用 Skill", "Skill", "web-helper", "Browse challenge pages"} {
		if !strings.Contains(text, want) {
			t.Fatalf("skills view missing %q:\n%s", want, text)
		}
	}
	key(tcell.KeyRight, 0)
	text = viewerText(t, screen, 90, 24)
	for _, want := range []string{"设置项", "当前值", "ubuntu-24.04-amd64", "/fixed/runtime", "/fixed/sentinel-shell", "/fixed/sentinel-python", "启用"} {
		if !strings.Contains(text, want) {
			t.Fatalf("runtime view missing %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"添加", "编辑", "删除", "自动检测", "保存", "Enter 编辑"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("environment view contains %q:\n%s", unwanted, text)
		}
	}
	beforeNavigation := text
	key(tcell.KeyRune, 'n')
	key(tcell.KeyRune, 'd')
	key(tcell.KeyDelete, 0)
	key(tcell.KeyEnter, 0)
	if !reflect.DeepEqual(cfgBefore, a.cfg) {
		t.Fatal("read-only viewer changed configuration in memory")
	}
	if a.prefs.edit != nil || a.settings || a.toolViewer == nil {
		t.Fatal("edit controls were activated from read-only viewer")
	}
	got, err := os.ReadFile(configPath)
	if err != nil || !reflect.DeepEqual(got, configBefore) {
		t.Fatal("read-only viewer changed configuration on disk")
	}
	if after := viewerText(t, screen, 90, 24); after != beforeNavigation {
		t.Fatal("non-navigation keys changed the rendered viewer")
	}
	key(tcell.KeyEscape, 0)
	if a.toolViewer != nil || a.backend != nil || a.settings {
		t.Fatal("Esc did not return from viewer to home")
	}
}

func TestToolsViewerKeyboardNavigationAndTabs(t *testing.T) {
	cfg := settings.Config{}
	for i := range 40 {
		cfg.Tools.List = append(cfg.Tools.List, settings.Tool{
			Kind: "CLI", Name: "tool-" + string(rune('a'+i%26)), Path: "entry",
		})
	}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(90, 24)
	a := app{ctx: t.Context(), cfg: cfg, screen: screen, h: 24}
	a.openToolsViewer()
	state := a.toolViewer
	key := func(k tcell.Key) { a.toolViewerKey(tcell.NewEventKey(k, 0, 0)) }
	key(tcell.KeyDown)
	if state.category != viewerTools || state.row != 1 {
		t.Fatalf("Down: category=%d row=%d", state.category, state.row)
	}
	key(tcell.KeyEnd)
	if state.row != 39 {
		t.Fatalf("End: row=%d", state.row)
	}
	key(tcell.KeyUp)
	key(tcell.KeyPgUp)
	if state.row != 22 {
		t.Fatalf("PageUp: row=%d", state.row)
	}
	key(tcell.KeyHome)
	key(tcell.KeyPgDn)
	if state.row != 16 {
		t.Fatalf("PageDown: row=%d", state.row)
	}
	key(tcell.KeyTab)
	if state.category != viewerSkills || state.row != 0 {
		t.Fatalf("Tab: category=%d row=%d", state.category, state.row)
	}
	key(tcell.KeyBacktab)
	if state.category != viewerTools {
		t.Fatalf("Backtab: category=%d", state.category)
	}
	key(tcell.KeyLeft)
	if state.category != viewerEnvironment {
		t.Fatalf("Left wrap: category=%d", state.category)
	}
	key(tcell.KeyRight)
	if state.category != viewerTools {
		t.Fatalf("Right wrap: category=%d", state.category)
	}
}

func TestToolsViewerShowsUnconfiguredEnvironment(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(90, 24)
	a := app{ctx: t.Context(), screen: screen}
	a.openToolsViewer()
	a.selectToolsViewerTab(viewerEnvironment)
	a.draw()
	if text := viewerText(t, screen, 90, 24); !strings.Contains(text, "未配置固定运行环境") {
		t.Fatalf("missing unconfigured state:\n%s", text)
	}
}
