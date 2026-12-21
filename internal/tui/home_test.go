package tui

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/service"
	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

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
		for _, h := range a.hits[len(homeActions):] {
			for x := h.x; x < h.x+h.w; x++ {
				if r, _, _, _ := screen.GetContent(x, h.y); r == '删' {
					t.Fatalf("unexpected row action at %d", w)
				}
			}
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
	press(tcell.KeyDelete)
	if a.pendingDelete != nil || !strings.Contains(a.note, "暂停") {
		t.Fatal("running project should be protected")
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
	draw("X", "停止后台", "Esc 退出界面", "Del 删除")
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
	for _, r := range "PpRrQq" {
		key(r)
	}
	if a.quit || a.disconnected {
		t.Fatal("retired home shortcuts still active")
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
