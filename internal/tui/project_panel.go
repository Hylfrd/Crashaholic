package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	autop "github.com/Hylfrd/Crashaholic/internal/auto"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/service"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

type projectPanel struct {
	before, next            runtime.Options
	beforeAuto              int
	autoMax                 int
	beforeFirstRoundSeconds int64
	firstRoundSeconds       int64
	mode                    string
	zone                    *time.Location
	servers                 []string
	row                     int
	first                   int
	editing                 bool
}

const (
	projectZone = iota
	projectStart
	projectEnd
	projectWriteups
	projectWebSearch
	projectServer
	projectAutoLimit
	projectFirstRound
)

func (a *app) openProjectPanel() {
	var o runtime.Options
	err := a.backend.call(service.Request{Action: "options"}, &o)
	if err != nil {
		a.note = err.Error()
		return
	}
	p := &projectPanel{before: o, next: o, mode: a.board.Mode}
	if a.board.Mode == "auto" {
		var policy autop.Policy
		if err := a.backend.call(service.Request{Action: "auto-policy"}, &policy); err != nil {
			a.note = err.Error()
			return
		}
		p.beforeAuto, p.autoMax = policy.MaxActiveChallenges, policy.MaxActiveChallenges
		var environment runtime.EnvironmentPolicySnapshot
		if err := a.backend.call(service.Request{Action: "environment-policy"}, &environment); err != nil {
			a.note = err.Error()
			return
		}
		p.beforeFirstRoundSeconds, p.firstRoundSeconds = environment.FirstRoundSeconds, environment.FirstRoundSeconds
	}
	if a.board.Mode == "manual" {
		p.first, p.row = projectWriteups, projectWriteups
	}
	if p.next.Zone == "" {
		p.next.Zone = "Asia/Shanghai"
	}
	p.zone, err = time.LoadLocation(p.next.Zone)
	if err != nil {
		a.note = "项目时区无效"
		return
	}
	p.servers = append([]string{""}, a.cfg.PlatformKeys()...)
	a.note = ""
	a.panelOptions = p
}

const localClock = "2006-01-02 15:04"
const projectSavedNote = "项目设置已保存"

func (a *app) projectSummary(x, bottom int) {
	if bottom < 16 {
		return
	}
	o := a.board.Options
	if a.board.Mode == "manual" {
		if o.Server != "" {
			a.put(x+2, 14, 22, "比赛接入", dim, panel, false)
			a.put(x+2, 15, 22, settings.PlatformLabel(o.Server), text, panel, false)
		}
		return
	}
	a.put(x+2, 14, 22, "比赛接入", dim, panel, false)
	server := o.Server
	if server == "" {
		server = "未选择"
	} else {
		server = settings.PlatformLabel(server)
	}
	a.put(x+2, 15, 22, server, text, panel, false)
	if bottom < 17 {
		return
	}
	schedule := "未到赛程"
	switch {
	case o.ManualStart && o.InWindow("auto"):
		schedule = "手动运行中"
	case o.Server == "" || o.Start <= 0 || o.End <= o.Start:
		schedule = "未设置"
	case o.InWindow("auto"):
		schedule = "运行中"
	}
	a.put(x+2, 16, 22, "赛程", dim, panel, false)
	a.put(x+2, 17, 22, schedule, text, panel, false)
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
	onOff := func(enabled bool) string {
		if enabled {
			return "开启"
		}
		return "关闭"
	}
	fields := []string{o.Zone, p.clock(o.Start), p.clock(o.End), onOff(o.Writeups), onOff(o.WebSearch), o.Server}
	if p.mode == "auto" {
		minutes := int64(0)
		if p.firstRoundSeconds > 0 {
			minutes = (p.firstRoundSeconds + 59) / 60
		}
		fields = append(fields, strconv.Itoa(p.autoMax), strconv.FormatInt(minutes, 10))
	}
	return fields
}

func projectFieldNames(mode string) []string {
	names := []string{"比赛时区", "开始时间", "结束时间", "生成 Writeup", "网络搜索", "比赛接入"}
	if mode == "auto" {
		names = append(names, "自动接题上限", "第一轮单容器时长")
	}
	return names
}

func (p *projectPanel) fieldCount() int {
	if p.mode == "auto" {
		return projectFirstRound + 1
	}
	return projectServer + 1
}

func (p *projectPanel) apply(value string) error {
	v := strings.TrimSpace(value)
	if p.row == projectFirstRound {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 || n > 1440 {
			return fmt.Errorf("请输入 0 到 1440 之间的分钟数，0 表示关闭")
		}
		p.firstRoundSeconds = n * 60
		return nil
	}
	if p.row == projectAutoLimit {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > autop.MaxAutoChallenges {
			return fmt.Errorf("请输入 1 到 %d 之间的整数", autop.MaxAutoChallenges)
		}
		p.autoMax = n
		return nil
	}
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
	if a.board.Mode == "auto" && !p.next.Unscheduled() {
		switch {
		case p.next.Start <= 0:
			p.row, a.note = projectStart, "请填写开始时间"
			return
		case p.next.End <= p.next.Start:
			p.row, a.note = projectEnd, "结束时间须晚于开始时间"
			return
		}
	}
	runtimeChanged := p.next != p.before
	autoChanged := p.mode == "auto" && p.autoMax != p.beforeAuto
	firstRoundChanged := p.mode == "auto" && p.firstRoundSeconds != p.beforeFirstRoundSeconds
	if !runtimeChanged && !autoChanged && !firstRoundChanged {
		a.note = projectSavedNote
		return
	}
	if runtimeChanged {
		if err := a.backend.call(service.Request{Action: "configure", Before: p.before, Next: p.next}, nil); err != nil {
			a.note = err.Error()
			return
		}
	}
	if autoChanged || firstRoundChanged {
		request := service.Request{Action: "auto-configure", AutoMaxChallenges: p.autoMax}
		if firstRoundChanged {
			seconds := p.firstRoundSeconds
			request.FirstRoundSeconds = &seconds
		}
		if err := a.backend.call(request, nil); err != nil {
			a.note = err.Error()
			return
		}
	}
	a.note = projectSavedNote
	a.refresh()
	if a.disconnected {
		return
	}
	// The service may also normalize schedule overrides. Use its committed
	// options as the baseline for the next edit in this same panel.
	p.before, p.next = a.board.Options, a.board.Options
	p.beforeAuto = p.autoMax
	p.beforeFirstRoundSeconds = p.firstRoundSeconds
	p.zone, _ = time.LoadLocation(p.next.Zone)
}

func projectEditableRow(row int) bool {
	return row < projectWriteups || row == projectAutoLimit || row == projectFirstRound
}

func (a *app) editProjectField() {
	p := a.panelOptions
	p.editing = true
	a.draft = editor{}
	a.draft.insert([]rune(p.fields()[p.row]))
	a.draft.edit(tcell.NewEventKey(tcell.KeyCtrlA, 0, 0), false)
}

func (a *app) projectKey(e *tcell.EventKey) {
	p := a.panelOptions
	k := e.Key()
	if a.pasted {
		if projectEditableRow(p.row) && k == tcell.KeyRune {
			if !p.editing {
				a.editProjectField()
			}
			a.draft.edit(e, true)
		}
		return
	}
	a.note = ""
	if k == tcell.KeyCtrlC {
		a.quit = true
		return
	}
	if k == tcell.KeyEscape {
		a.panelOptions = nil
		a.draft = editor{}
		return
	}
	if p.editing {
		switch k {
		case tcell.KeyEnter, tcell.KeyTab, tcell.KeyBacktab, tcell.KeyUp, tcell.KeyDown:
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
	}
	switch k {
	case tcell.KeyEnter:
		a.saveProjectPanel()
	case tcell.KeyF2, tcell.KeyRune:
		if projectEditableRow(p.row) {
			a.editProjectField()
			if k == tcell.KeyRune {
				a.draft.edit(e, false)
			}
		}
	case tcell.KeyDown, tcell.KeyTab, tcell.KeyUp, tcell.KeyBacktab:
		d := 1
		if k == tcell.KeyUp || k == tcell.KeyBacktab {
			d = -1
		}
		count := p.fieldCount() - p.first
		p.row = p.first + (p.row-p.first+d+count)%count
	case tcell.KeyDelete:
		switch p.row {
		case projectStart:
			p.next.Start = 0
		case projectEnd:
			p.next.End = 0
		case projectServer:
			p.next.Server = ""
		}
	case tcell.KeyLeft, tcell.KeyRight:
		switch p.row {
		case projectWriteups:
			p.next.Writeups = !p.next.Writeups
		case projectWebSearch:
			p.next.WebSearch = !p.next.WebSearch
		case projectServer:
			if len(p.servers) <= 1 {
				a.note = "可在设置中添加比赛 MCP、API 或 SDK"
				return
			}
			d := 1
			if k == tcell.KeyLeft {
				d = -1
			}
			i := max(0, slices.Index(p.servers, p.next.Server))
			p.next.Server = p.servers[(i+d+len(p.servers))%len(p.servers)]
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
	h := 7 + (p.fieldCount()-p.first)*step
	x, y := (a.w-w)/2, (a.h-1-h)/2
	a.fill(x, y, w, h, panel)
	a.put(x, y, w, strings.Repeat("━", w), brand, panel, false)
	a.put(x+3, y+1, w-6, "项目设置    "+a.board.Name, white, panel, true)
	status := "未到赛程"
	if a.board.Mode == "manual" {
		status = a.board.Phase
	} else {
		switch {
		case o.ManualStart && o.InWindow("auto"):
			status = "手动运行中"
		case o.Server == "":
			status = "未选择比赛服务"
		case o.Start <= 0 || o.End <= o.Start || (o.Start == 0) != (o.End == 0):
			status = "赛程不完整"
		case o.InWindow("auto"):
			status = "赛程运行中"
		}
	}
	a.put(x+3, y+3, w-6, modeName(a.board.Mode)+"    "+status, mint, panel, false)
	values := p.fields()
	for i, name := range projectFieldNames(p.mode) {
		if i < p.first {
			continue
		}
		row := y + 5 + (i-p.first)*step
		bg, fg := panel, text
		if i == p.row {
			bg, fg = active, white
		}
		a.fill(x+2, row, w-4, 1, bg)
		a.put(x+3, row, 17, name, fg, bg, true)
		v := values[i]
		if i == projectServer && v != "" {
			v = settings.PlatformLabel(v)
		}
		placeholder := false
		if v == "" {
			placeholder = true
			if i == projectStart || i == projectEnd {
				v = "YYYY-MM-DD HH:MM"
			} else {
				v = "未设置"
			}
		}
		if p.editing && p.row == i {
			a.fill(x+21, row, w-25, 1, panel)
			a.input(x+21, row, w-25)
		} else if i >= projectWriteups && i <= projectServer {
			a.put(x+21, row, 2, "‹", mint, bg, true)
			a.put(x+24, row, w-31, v, fg, bg, false)
			a.put(x+w-5, row, 2, "›", mint, bg, true)
		} else {
			valueFG := fg
			if placeholder && i != p.row {
				valueFG = dim
			}
			a.put(x+21, row, w-25, v, valueFG, bg, false)
		}
		if !p.editing {
			click := func(k tcell.Key) func() {
				return func() { p.row = i; a.projectKey(tcell.NewEventKey(k, 0, 0)) }
			}
			if i >= projectWriteups && i <= projectServer {
				a.hits = append(a.hits, hit{x + 2, row, 18, 1, func() { p.row = i; a.note = "" }},
					hit{x + 20, row, 4, 1, click(tcell.KeyLeft)}, hit{x + 24, row, w - 26, 1, click(tcell.KeyRight)})
			} else {
				a.hits = append(a.hits, hit{x + 2, row, w - 4, 1, click(tcell.KeyF2)})
			}
		}
	}
	prefix, confirm, cancel := "↑↓ 选择    ←→ 切换    ", "Enter 保存", "Esc 退出"
	if projectEditableRow(p.row) {
		prefix = "↑↓ 选择    F2 编辑    "
		if p.editing {
			prefix = "Tab 下一项    "
			if p.row == projectStart || p.row == projectEnd {
				prefix += "格式 YYYY-MM-DD HH:MM    "
			} else if p.row == projectZone {
				prefix += "例如 Asia/Shanghai 或 UTC    "
			}
		} else if p.row == projectStart || p.row == projectEnd {
			prefix += "格式 YYYY-MM-DD HH:MM    Del 清空    "
		}
	}
	a.put(x+3, y+h-2, w-6, a.note, gold, panel, false)
	a.footer(prefix+confirm+"    "+cancel, text)
	left := 2 + rw.StringWidth(prefix)
	a.hits = append(a.hits,
		hit{left, a.h - 1, rw.StringWidth(confirm), 1, func() { a.projectKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0)) }},
		hit{left + rw.StringWidth(confirm) + 4, a.h - 1, rw.StringWidth(cancel), 1, func() { a.projectKey(tcell.NewEventKey(tcell.KeyEscape, 0, 0)) }},
	)
}
