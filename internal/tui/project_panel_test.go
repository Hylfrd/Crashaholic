package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/runtime"
	"github.com/gdamore/tcell/v2"
)

func TestProjectSettingsEnumKeysAndMouse(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	a := app{screen: screen, backend: &backend{id: "fixture"}, board: board{Mode: "manual", Paused: true}}
	press := func(k tcell.Key) { a.key(tcell.NewEventKey(k, 0, 0)) }
	click := func(label string) {
		t.Helper()
		a.w, a.h = screen.Size()
		a.drawProjectPanel()
		for y := range a.h {
			var text strings.Builder
			var cols []int
			for x := 0; x < a.w; {
				r, _, _, w := screen.GetContent(x, y)
				text.WriteRune(r)
				cols = append(cols, x)
				x += max(1, w)
			}
			s := text.String()
			if strings.Contains(s, "删除项目") || strings.Contains(s, "比赛时区") {
				t.Fatal(s)
			}
			if i := strings.Index(s, label); i >= 0 {
				x := cols[len([]rune(s[:i]))]
				a.mouse(tcell.NewEventMouse(x, y, tcell.Button1, 0))
				return
			}
		}
		t.Fatalf("missing %q", label)
	}
	for _, w := range []int{72, 120} {
		screen.SetSize(w, 20)
		p := &projectPanel{first: projectWriteups, row: projectWriteups, zone: time.UTC, servers: []string{"", "contest-a", "contest-b"}}
		a.panelOptions = p
		a.mouse(tcell.NewEventMouse(40, 10, tcell.WheelDown, 0))
		if p.row != projectWebSearch || a.scroll != 0 {
			t.Fatal("wheel scrolled the underlying session")
		}
		a.mouse(tcell.NewEventMouse(40, 10, tcell.WheelUp, 0))
		press(tcell.KeyRight)
		if !p.next.Writeups || p.before.Writeups {
			t.Fatal("wrong Writeup draft")
		}
		click("‹")
		if p.next.Writeups || a.panelOptions == nil {
			t.Fatal("arrow should update draft only")
		}
		press(tcell.KeyDown)
		if p.row != projectWebSearch || p.fields()[p.row] != "关闭" {
			t.Fatal("web search should default to off")
		}
		press(tcell.KeyRight)
		if !p.next.WebSearch || p.before.WebSearch || p.next.Writeups {
			t.Fatal("web search toggle changed other settings")
		}
		click("开启")
		if p.next.WebSearch || a.panelOptions == nil {
			t.Fatal("web search mouse toggle should only edit the draft")
		}
		press(tcell.KeyDown)
		press(tcell.KeyLeft)
		if p.next.Server != "contest-b" {
			t.Fatal("MCP left wrap failed")
		}
		click("contest-b")
		if p.next.Server != "" || a.panelOptions == nil {
			t.Fatal("MCP mouse wrap failed")
		}
		click("Enter 保存")
		if a.panelOptions != p || !strings.Contains(a.note, "已保存") {
			t.Fatal("Enter should save without closing settings")
		}
		press(tcell.KeyCtrlD)
		if a.pendingDelete != nil || a.panelOptions != p {
			t.Fatal("settings must not offer project deletion")
		}
		press(tcell.KeyRight)
		click("Esc 退出")
		if a.panelOptions != nil || a.board.Options.Server != "" {
			t.Fatal("draft was not discarded")
		}
	}
}

func TestProjectSettingsPartialSchedule(t *testing.T) {
	o := runtime.Options{Zone: "UTC", Server: "fixture"}
	p := &projectPanel{before: o, next: o, row: projectStart, zone: time.UTC}
	a := app{board: board{Mode: "auto", Options: o}, panelOptions: p}
	press := func(k tcell.Key) { a.key(tcell.NewEventKey(k, 0, 0)) }
	typeDate := func(value string) {
		t.Helper()
		for _, r := range value {
			a.key(tcell.NewEventKey(tcell.KeyRune, r, 0))
		}
	}
	typeDate("2027-03-01 10:00")
	press(tcell.KeyEnter)
	if p.editing || p.row != projectEnd || p.next.Start <= 0 || p.next.End != 0 || a.panelOptions == nil {
		t.Fatalf("partial draft: %+v", p)
	}
	typeDate("n/a")
	press(tcell.KeyEnter)
	if !p.editing || a.note == "" {
		t.Fatal("invalid date dismissed editor")
	}
	press(tcell.KeyCtrlA)
	typeDate("2027-03-01 12:00")
	press(tcell.KeyTab)
	if p.editing || p.row != projectWriteups || p.next.End-p.next.Start != (2*time.Hour).Milliseconds() {
		t.Fatal("range not editable")
	}
	press(tcell.KeyDown)
	press(tcell.KeyLeft)
	if !p.next.WebSearch || p.next.Writeups || p.next.Server != o.Server {
		t.Fatal("automatic project search was not toggled independently")
	}
	press(tcell.KeyEscape)
	if a.panelOptions != nil || a.board.Options != o {
		t.Fatal("Esc must discard unpublished schedule")
	}
}
