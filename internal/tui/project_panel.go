package tui

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/service"
	"github.com/gdamore/tcell/v2"
)

type projectPanel struct {
	before, next runtime.Options
	zone         *time.Location
	servers      []string
	row          int
	editing      bool
}

const (
	projectZone = iota
	projectStart
	projectEnd
	projectWriteups
	projectServer
	projectSave
)

func (a *app) openProjectPanel() {
	var o runtime.Options
	err := a.backend.call(service.Request{Action: "options"}, &o)
	if err != nil {
		a.note = err.Error()
		return
	}
	p := &projectPanel{before: o, next: o}
	if p.next.Zone == "" {
		p.next.Zone = "Asia/Shanghai"
	}
	p.zone, err = time.LoadLocation(p.next.Zone)
	if err != nil {
		a.note = "项目时区无效"
		return
	}
	p.servers = append([]string{""}, slices.Sorted(maps.Keys(a.cfg.Servers))...)
	a.note = ""
	a.panelOptions = p
}

const localClock = "2006-01-02 15:04"

func matchPhase(o runtime.Options, mode string) string {
	now := time.Now().UnixMilli()
	switch {
	case o.Paused:
		return "已暂停"
	case mode == "auto" && o.Server == "":
		return "待配置"
	case mode == "auto" && o.Unscheduled():
		return "比赛中"
	case o.End > 0 && now >= o.End:
		return "已结束"
	case mode == "auto" && (o.Start == 0 || o.End == 0):
		return "待配置"
	case o.Start > now:
		return "未开赛"
	case o.Start > 0:
		return "比赛中"
	}
	return "运行中"
}

func (a *app) projectSummary(x, bottom int) {
	if bottom <= 14 {
		return
	}
	o := a.board.Options
	a.put(x+2, 14, 22, "S  项目设置", mint, panel, true)
	a.hits = append(a.hits, hit{x + 1, 14, 24, 1, a.openProjectPanel})
	if bottom < 21 {
		return
	}
	if o.Unscheduled() {
		if a.board.Mode == "auto" {
			a.put(x+2, 16, 22, "手动启停", dim, panel, false)
			a.put(x+2, 17, 22, "后台重启后按 P 开始", text, panel, false)
		} else if o.Server != "" {
			a.put(x+2, 16, 22, "项目 MCP", dim, panel, false)
			a.put(x+2, 17, 22, o.Server, text, panel, false)
		}
		return
	}
	loc, err := time.LoadLocation(o.Zone)
	if err != nil {
		return
	}
	a.put(x+2, 16, 22, o.Zone, dim, panel, false)
	for i, ms := range []int64{o.Start, o.End} {
		label := []string{"开始  ", "结束  "}[i]
		a.put(x+2, 17+i, 22, label+time.UnixMilli(ms).In(loc).Format("01-02 15:04"), text, panel, false)
	}
}

func (p *projectPanel) clock(ms int64) string {
	if ms == 0 {
		return ""
	}
	layout := localClock
	if ms%60000 != 0 {
		layout += ":05.999"
	}
	return time.UnixMilli(ms).In(p.zone).Format(layout)
}

func (p *projectPanel) fields() []string {
	o := p.next
	wp := "关闭"
	if o.Writeups {
		wp = "开启"
	}
	return []string{o.Zone, p.clock(o.Start), p.clock(o.End), wp, o.Server, ""}
}

func (p *projectPanel) apply(value string) error {
	v := strings.TrimSpace(value)
	if p.row == projectZone {
		loc, err := time.LoadLocation(v)
		if err != nil || v == "" || v == "Local" {
			return fmt.Errorf("请输入有效时区，例如 Asia/Shanghai 或 UTC")
		}
		p.zone, p.next.Zone = loc, v
		return nil
	}
	var millis int64
	if v != "" {
		layout := localClock
		if len(v) > 16 {
			layout += ":05"
		}
		t, err := time.ParseInLocation(layout, v, p.zone)
		if err != nil || len(v) < 16 || t.Format(localClock) != v[:16] || t.UnixMilli() <= 0 {
			return fmt.Errorf("请按 YYYY-MM-DD HH:MM 输入有效时间")
		}
		millis = t.UnixMilli()
	}
	if p.row == projectStart {
		p.next.Start = millis
	} else {
		p.next.End = millis
	}
	return nil
}

func (a *app) saveProjectPanel() {
	p := a.panelOptions
	if err := a.backend.call(service.Request{Action: "configure", Before: p.before, Next: p.next}, nil); err != nil {
		a.note = err.Error()
		return
	}
	a.panelOptions = nil
	a.note = "项目设置已保存"
	a.refresh()
}

func (a *app) projectKey(e *tcell.EventKey) {
	p := a.panelOptions
	k := e.Key()
	if a.pasted {
		if p.editing && k == tcell.KeyRune {
			a.draft.edit(e, true)
		}
		return
	}
	a.note = ""
	if k == tcell.KeyCtrlC {
		a.quit = true
		return
	}
	if p.editing {
		switch k {
		case tcell.KeyEscape:
		case tcell.KeyCtrlS, tcell.KeyEnter:
			if err := p.apply(string(a.draft.text)); err != nil {
				a.note = err.Error()
				return
			}
		default:
			a.draft.edit(e, false)
			return
		}
		p.editing = false
		a.draft = editor{}
		if k != tcell.KeyCtrlS {
			return
		}
	}
	switch k {
	case tcell.KeyEscape:
		a.panelOptions = nil
	case tcell.KeyCtrlD:
		a.askDelete()
	case tcell.KeyCtrlS:
		a.saveProjectPanel()
	case tcell.KeyDown, tcell.KeyTab, tcell.KeyUp, tcell.KeyBacktab:
		d := 1
		if k == tcell.KeyUp || k == tcell.KeyBacktab {
			d = -1
		}
		p.row = (p.row + d + projectSave + 1) % (projectSave + 1)
	case tcell.KeyDelete:
		switch p.row {
		case projectStart:
			p.next.Start = 0
		case projectEnd:
			p.next.End = 0
		case projectServer:
			p.next.Server = ""
		}
	case tcell.KeyEnter, tcell.KeyLeft, tcell.KeyRight:
		switch p.row {
		case projectWriteups:
			p.next.Writeups = !p.next.Writeups
		case projectServer:
			if len(p.servers) <= 1 {
				a.note = "可在 Main 中单独粘贴 MCP 配置"
				return
			}
			d := 1
			if k == tcell.KeyLeft {
				d = -1
			}
			i := max(0, slices.Index(p.servers, p.next.Server))
			p.next.Server = p.servers[(i+d+len(p.servers))%len(p.servers)]
		case projectSave:
			if k == tcell.KeyEnter {
				a.saveProjectPanel()
			}
		default:
			if k != tcell.KeyEnter {
				return
			}
			p.editing = true
			a.draft = editor{}
			a.draft.insert([]rune(p.fields()[p.row]))
			a.draft.edit(tcell.NewEventKey(tcell.KeyCtrlA, 0, 0), false)
		}
	}
}

func (a *app) drawProjectPanel() {
	p := a.panelOptions
	o := p.next
	a.hits = nil
	w := min(78, a.w-6)
	step := 1
	if a.h >= 24 {
		step = 2
	}
	h := 10 + 6*step
	x, y := (a.w-w)/2, (a.h-1-h)/2
	a.fill(x, y, w, h, panel)
	a.put(x, y, w, strings.Repeat("━", w), brand, panel, false)
	a.put(x+3, y+1, w-21, "项目设置    "+a.board.Name, white, panel, true)
	if !p.editing {
		a.put(x+w-17, y+1, 15, "Ctrl+D 删除项目", red, panel, false)
		a.hits = append(a.hits, hit{x + w - 17, y + 1, 15, 1, a.askDelete})
	}
	status := "手动启停"
	now := time.Now().UnixMilli()
	switch {
	case (o.Start == 0) != (o.End == 0) || o.Start > 0 && o.End <= o.Start:
		status = "赛程不完整"
	case a.board.Mode == "auto" && o.Server == "":
		status = "未选择比赛服务"
	case o.End > 0 && now >= o.End:
		status = "已结束"
	case o.Start > now:
		status = "未开始"
	case o.Start > 0:
		status = "比赛中"
	case a.board.Mode == "manual":
		status = "不限时"
	}
	if a.board.Paused {
		status += "   已暂停"
	}
	if o.End > o.Start && o.Start > 0 {
		minutes := (o.End - o.Start) / 60000
		status += fmt.Sprintf("   时长 %d 小时 %d 分", minutes/60, minutes%60)
	}
	a.put(x+3, y+3, w-6, modeName(a.board.Mode)+"    "+status, mint, panel, false)
	values := p.fields()
	for i, name := range []string{"比赛时区", "开始时间", "结束时间", "生成 Writeup", "项目 MCP", "保存设置"} {
		row := y + 5 + i*step
		bg, fg := panel, text
		if i == p.row {
			bg, fg = active, white
		}
		a.fill(x+2, row, w-4, 1, bg)
		a.put(x+3, row, 17, name, fg, bg, true)
		v := values[i]
		if i == projectSave {
			v = "Ctrl+S"
		} else if v == "" {
			v = "未设置"
		}
		if p.editing && p.row == i {
			a.fill(x+21, row, w-25, 1, panel)
			a.input(x+21, row, w-25)
		} else {
			if i == projectServer || i == projectWriteups {
				v = "‹  " + v + "  ›"
			}
			a.put(x+21, row, w-25, v, fg, bg, false)
		}
		if !p.editing {
			a.hits = append(a.hits, hit{x + 2, row, w - 4, 1, func() { p.row = i; a.projectKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0)) }})
		}
	}
	clockHint := "YYYY-MM-DD HH:MM    Delete 清空    两项都留空可手动启停"
	hints := []string{"例如 Asia/Shanghai 或 UTC，切换时区保持比赛时刻不变", clockHint, clockHint, "← → 切换是否生成解题报告", "← → 选择已配置的比赛服务", "仅保存配置，暂停和恢复请在项目内按 P"}
	if a.board.Mode == "auto" && o.Unscheduled() {
		hints[projectSave] = "留空时按 P 开始或停止，后台重启后需按 P"
	}
	if a.board.Mode == "manual" {
		hints[projectServer] = "← → 选择 Main 使用的 MCP，手动收题与交付保持不变"
	}
	a.put(x+3, y+h-2, w-6, hints[p.row], dim, panel, false)
	if p.editing {
		a.footer("Enter 确认输入    Ctrl+S 保存    Esc 取消输入", text)
	} else {
		a.footer("↑↓ 选择    Enter 编辑    Ctrl+S 保存    Esc 放弃", text)
	}
}
