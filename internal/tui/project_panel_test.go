package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/service"
	"github.com/gdamore/tcell/v2"
)

func TestProjectSettingsEnumKeysAndMouse(t *testing.T) {
	if got := projectFieldNames("auto")[projectWebSearch]; got != "网络搜索" {
		t.Fatalf("project search label = %q", got)
	}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	a := app{screen: screen, backend: &backend{id: "fixture"}, board: board{Mode: "manual", Options: runtime.Options{Paused: true}}}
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
		if a.panelOptions != p || a.note != projectSavedNote {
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

func TestProjectSettingsSaveUsesOneSharedFeedback(t *testing.T) {
	o := runtime.Options{Zone: "Asia/Shanghai", Server: "fixture", Paused: true}
	p := &projectPanel{before: o, next: o, mode: "auto", beforeAuto: 5, autoMax: 5}
	a := app{board: board{Mode: "auto", Options: o}, panelOptions: p}
	a.saveProjectPanel()
	if a.note != projectSavedNote {
		t.Fatalf("save feedback=%q, want %q", a.note, projectSavedNote)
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

func TestProjectSettingsAutomaticLimitOnlyForAutomaticProjects(t *testing.T) {
	autoPanel := &projectPanel{mode: "auto", autoMax: 5, row: projectAutoLimit}
	if got := len(autoPanel.fields()); got != 8 {
		t.Fatalf("automatic project fields = %d, want 8", got)
	}
	if err := autoPanel.apply("999"); err != nil || autoPanel.autoMax != 999 {
		t.Fatalf("apply automatic limit: max=%d err=%v", autoPanel.autoMax, err)
	}
	if err := autoPanel.apply("0"); err == nil {
		t.Fatal("zero automatic limit was accepted")
	}
	if err := autoPanel.apply("1000"); err == nil {
		t.Fatal("oversized automatic limit was accepted")
	}
	autoPanel.row = projectFirstRound
	if got := projectFieldNames("auto")[projectFirstRound]; got != "第一轮单容器时长" {
		t.Fatalf("first-round label=%q", got)
	}
	if err := autoPanel.apply("15"); err != nil || autoPanel.firstRoundSeconds != 900 {
		t.Fatalf("apply first-round minutes: seconds=%d err=%v", autoPanel.firstRoundSeconds, err)
	}
	if err := autoPanel.apply("0"); err != nil || autoPanel.firstRoundSeconds != 0 {
		t.Fatalf("disable first-round minutes: seconds=%d err=%v", autoPanel.firstRoundSeconds, err)
	}
	for _, invalid := range []string{"-1", "1441", "x"} {
		if err := autoPanel.apply(invalid); err == nil {
			t.Fatalf("invalid first-round minutes accepted: %q", invalid)
		}
	}
	manualPanel := &projectPanel{mode: "manual", autoMax: 0}
	if got := len(manualPanel.fields()); got != 6 {
		t.Fatalf("manual project fields = %d, want 6", got)
	}
}

func TestAutomaticProjectSettingsShowTimeFormat(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(120, 30)
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	o := runtime.Options{Zone: "Asia/Shanghai"}
	p := &projectPanel{before: o, next: o, mode: "auto", zone: loc, row: projectStart, servers: []string{""}}
	a := app{screen: screen, board: board{Name: "demo", Mode: "auto", Phase: "未到赛程", Options: o}, panelOptions: p}
	a.w, a.h = screen.Size()
	render := func() string {
		t.Helper()
		a.drawProjectPanel()
		var text strings.Builder
		for y := 0; y < a.h; y++ {
			for x := 0; x < a.w; {
				r, _, _, w := screen.GetContent(x, y)
				text.WriteRune(r)
				x += max(1, w)
			}
			text.WriteByte('\n')
		}
		return text.String()
	}
	plain := render()
	for _, want := range []string{"比赛时区", "开始时间", "结束时间", "YYYY-MM-DD HH:MM", "自动接题上限", "第一轮单容器时长"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("automatic settings missing %q:\n%s", want, plain)
		}
	}
	a.key(tcell.NewEventKey(tcell.KeyF2, 0, 0))
	editing := render()
	if !strings.Contains(editing, "格式 YYYY-MM-DD HH:MM") {
		t.Fatalf("time editor did not show its format:\n%s", editing)
	}
}

func TestHomeAutomaticProjectUsesScheduleLabels(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(120, 20)
	a := app{screen: screen, menu: projectOffset, projects: []service.ProjectState{{
		Info:    project.Info{Name: "auto-demo", Mode: "auto"},
		Options: runtime.Options{Paused: true},
	}}}
	a.w, a.h = screen.Size()
	a.draw()
	var text strings.Builder
	for y := 0; y < a.h; y++ {
		for x := 0; x < a.w; {
			r, _, _, w := screen.GetContent(x, y)
			text.WriteRune(r)
			x += max(1, w)
		}
		text.WriteByte('\n')
	}
	for _, want := range []string{"自动", "未到赛程", "P 手动启动赛程"} {
		if !strings.Contains(text.String(), want) {
			t.Fatalf("home missing %q:\n%s", want, text.String())
		}
	}
}
