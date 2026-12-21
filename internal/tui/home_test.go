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

func TestStopBackendRequiresConfirmation(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(72, 20)
	a := app{ctx: t.Context(), cfg: settings.Config{Root: t.TempDir()}, screen: screen, servicePID: 4321,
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
		for _, label := range labels {
			if !strings.Contains(text.String(), label) {
				t.Fatalf("missing %q:\n%s", label, text.String())
			}
		}
	}
	key := func(r rune) { a.key(tcell.NewEventKey(tcell.KeyRune, r, 0)) }
	draw("X", "停止后台", "Q 仅退出界面", "后台 PID 4321", "执行 3", "排队 6")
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
	key('Q')
	if !a.quit || a.stopping != nil {
		t.Fatal("Q must exit only the interface")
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
