package tui

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/service"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestHomeOpensReadOnlyToolViewer(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(72, 20)
	a := app{ctx: t.Context(), cfg: settings.Config{Root: t.TempDir()}, screen: screen}
	a.draw()
	var text strings.Builder
	for y := range a.h {
		for x := 0; x < a.w; {
			r, _, _, w := screen.GetContent(x, y)
			text.WriteRune(r)
			x += max(1, w)
		}
	}
	if !strings.Contains(text.String(), "工具与环境") {
		t.Fatal("missing tools and environment shortcut")
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, 't', 0))
	if a.toolViewer == nil || a.settings || a.backend != nil || len(homeActions) != 5 || homeTools != 3 || homeStop != 4 {
		t.Fatal("T did not open the read-only tool viewer")
	}
	a.draw()
	text.Reset()
	for y := range a.h {
		for x := 0; x < a.w; {
			r, _, _, w := screen.GetContent(x, y)
			text.WriteRune(r)
			x += max(1, w)
		}
	}
	if !strings.Contains(text.String(), "只读") {
		t.Fatal("tool viewer is not marked read-only")
	}
	a.key(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	if a.toolViewer != nil {
		t.Fatal("Esc did not close tool viewer")
	}
}

func TestHomeDeleteTargetsSelectedProject(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	a := app{screen: screen, projects: make([]service.ProjectState, 2)}
	for i, name := range []string{"test", "test2"} {
		a.projects[i].Name, a.projects[i].ID = name, name
		a.projects[i].Options.Paused = true
	}
	press := func(k tcell.Key) { a.key(tcell.NewEventKey(k, 0, 0)) }
	for _, w := range []int{72, 120} {
		screen.SetSize(w, 20)
		a.menu = projectOffset
		a.draw()
		h := a.hits[projectOffset]
		var row strings.Builder
		for x := h.x; x < h.x+h.w; {
			r, _, style, width := screen.GetContent(x, h.y)
			if _, bg, _ := style.Decompose(); bg != active {
				t.Fatalf("project row selection ends early at %d/%d", x, w)
			}
			row.WriteRune(r)
			x += max(width, 1)
		}
		if !strings.Contains(row.String(), "手动  已暂停") {
			t.Fatalf("missing mode or status: %q", row.String())
		}
		a.menu = projectOffset + 1
		press(tcell.KeyDelete)
		if a.pendingDelete == nil || a.pendingDelete.ID != "test2" {
			t.Fatal("wrong project pending")
		}
		press(tcell.KeyEnter)
		if a.pendingDelete != nil {
			t.Fatal("Enter must cancel deletion")
		}
		a.menu = projectOffset
		press(tcell.KeyDelete)
		if a.pendingDelete == nil || a.pendingDelete.ID != "test" {
			t.Fatal("Delete did not target the selected project")
		}
		press(tcell.KeyEscape)
	}
	a.projects[0].Options.Paused = false
	a.projects[0].Running = 2
	press(tcell.KeyDelete)
	if a.pendingDelete == nil || a.pendingDelete.ID != "test" || a.projects[0].Options.Paused {
		t.Fatal("running project must go straight to confirmation without pausing")
	}
	a.projects[0], a.projects[1] = a.projects[1], a.projects[0]
	a.draw()
	if a.pendingDelete.ID != "test" {
		t.Fatal("project order changed deletion target")
	}
	press(tcell.KeyEnter)
	if a.pendingDelete != nil || a.projects[1].Options.Paused || a.projects[1].Running != 2 {
		t.Fatal("cancel affected the running project")
	}
}

func TestStopBackendRequiresConfirmation(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(72, 20)
	a := app{ctx: t.Context(), cfg: settings.Config{Root: t.TempDir()}, screen: screen,
		projects: []service.ProjectState{{Running: 2, Queued: 1}, {Running: 1, Queued: 5}}}
	draw := func(labels ...string) {
		t.Helper()
		a.draw()
		var text strings.Builder
		for y := range a.h {
			for x := 0; x < a.w; {
				r, _, _, w := screen.GetContent(x, y)
				text.WriteRune(r)
				x += max(1, w)
			}
			text.WriteByte('\n')
		}
		if strings.Contains(text.String(), "后台 PID") || strings.Contains(text.String(), "排队 6") {
			t.Fatal("service diagnostics leaked onto home")
		}
		for _, label := range labels {
			if !strings.Contains(text.String(), label) {
				t.Fatalf("missing %q:\n%s", label, text.String())
			}
		}
	}
	key := func(r rune) { a.key(tcell.NewEventKey(tcell.KeyRune, r, 0)) }
	draw("X", "停止后台", "Esc 退出界面", "Del 删除", "P 暂停/继续")
	key('X')
	draw("全部项目", "中断", "保留项目和历史记录", "其他终端", "Enter 取消")
	a.paste(true)
	key('Y')
	a.paste(false)
	if a.stopping != nil || !a.confirmStop {
		t.Fatal("pasted text changed confirmation")
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
	if a.confirmStop || a.stopping != nil || a.quit {
		t.Fatal("Enter must cancel by default")
	}
	a.key(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	if !a.quit || a.stopping != nil {
		t.Fatal("Esc must exit only the interface")
	}
	a.quit = false
	draw()
	click := func(h hit) { a.mouse(tcell.NewEventMouse(h.x, h.y, tcell.Button1, 0)) }
	click(a.hits[homeStop])
	draw("停止后台并退出")
	click(a.hits[0])
	if a.confirmStop || a.stopping != nil {
		t.Fatal("clicking cancel did not dismiss dialog")
	}
	key('x')
	draw()
	click(a.hits[1])
	// The temporary root has no socket. Only the Linux service supports
	// shutdown; other systems still return a result to the event loop.
	select {
	case err := <-a.stopping:
		if err != nil && runtime.GOOS == "linux" {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("confirmed stop not acknowledged")
	}
}
