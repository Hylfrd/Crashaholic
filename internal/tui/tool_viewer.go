package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/environment"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

const (
	viewerTools = iota
	viewerSkills
	viewerEnvironment
)

var toolsViewerTabs = []string{"工具列表", "Skills", "环境"}

type toolsViewerState struct {
	category, row int
}

type viewerEnvironmentRow struct {
	label, value string
}

func (a *app) openToolsViewer() {
	a.toolViewer = &toolsViewerState{}
	a.note = ""
	a.hits = nil
}

func (a *app) closeToolsViewer() {
	a.toolViewer = nil
	a.note = ""
	a.hits = nil
}

func toolsViewerCount(cfg settings.Config, category int) int {
	switch category {
	case viewerSkills:
		return len(cfg.Tools.Manuals)
	case viewerEnvironment:
		return len(viewerEnvironmentRows(cfg.Tools.Runtime))
	default:
		return len(cfg.Tools.List)
	}
}

func viewerEnvironmentRows(runtime *environment.Runtime) []viewerEnvironmentRow {
	if runtime == nil {
		return []viewerEnvironmentRow{{label: "状态", value: "未配置固定运行环境"}}
	}
	sandbox := "未启用"
	if runtime.Sandbox {
		sandbox = "启用"
	}
	return []viewerEnvironmentRow{
		{label: "平台档案", value: valueOrDash(runtime.Platform)},
		{label: "数据根目录", value: valueOrDash(runtime.DataRoot)},
		{label: "应用根目录", value: valueOrDash(runtime.AppRoot)},
		{label: "运行目录", value: valueOrDash(runtime.Dir)},
		{label: "Shell", value: valueOrDash(runtime.Shell)},
		{label: "Python", value: valueOrDash(runtime.Python)},
		{label: "沙盒启动器", value: valueOrDash(runtime.Launcher)},
		{label: "沙盒", value: sandbox},
		{label: "PATH", value: valueOrDash(strings.Join(runtime.Path, " : "))},
	}
}

func valueOrDash(value string) string {
	if value == "" {
		return "—"
	}
	return value
}

func (a *app) toolsViewerView() {
	state := a.toolViewer
	w := min(120, a.w-4)
	x := (a.w - w) / 2
	a.top("工具与环境", "只读")
	for i, label := range toolsViewerTabs {
		left, right := x+i*w/len(toolsViewerTabs), x+(i+1)*w/len(toolsViewerTabs)
		bg, fg := panel, text
		if i == state.category {
			bg, fg = active, mint
		}
		a.fill(left, 2, right-left-1, 1, bg)
		a.put(left+2, 2, right-left-3, label, fg, bg, true)
		tab := i
		a.hits = append(a.hits, hit{left, 2, right - left, 1, func() { a.selectToolsViewerTab(tab) }})
	}
	if state.category == viewerEnvironment {
		a.toolsViewerEnvironment(x, 4, w)
	} else {
		a.toolsViewerTable(x, 4, w)
	}
	a.footer("只读 · ←→/Tab 切页 · ↑↓/Home/End/PgUp/PgDn 浏览 · Esc 返回", text)
}

func (a *app) selectToolsViewerTab(category int) {
	state := a.toolViewer
	state.category = (category + len(toolsViewerTabs)) % len(toolsViewerTabs)
	state.row = 0
	a.note = ""
}

func (a *app) toolsViewerTable(x, y, w int) {
	state := a.toolViewer
	n := toolsViewerCount(a.cfg, state.category)
	state.row = max(0, min(state.row, n-1))
	header := "类型"
	empty := "暂无工具"
	if state.category == viewerSkills {
		header = "通用 Skill"
		empty = "暂无通用 Skill"
	}
	a.put(x+2, y, 14, header, dim, ground, true)
	a.put(x+17, y, 19, "名称", dim, ground, true)
	a.put(x+37, y, w-49, "用途", dim, ground, true)
	if n > 0 {
		a.put(x+w-12, y, 12, fmt.Sprintf("%d / %d", state.row+1, n), dim, ground, false)
	}
	a.rule(x, y+1, w)
	y += 2
	if n == 0 {
		a.put(x+2, y+1, w-4, empty, dim, ground, false)
		return
	}
	rows := max(1, a.h-y-1)
	start := min(max(0, state.row-rows/2), max(0, n-rows))
	for i := start; i < min(n, start+rows); i++ {
		var kind, name, summary string
		if state.category == viewerSkills {
			path := a.cfg.Tools.Manuals[i]
			kind = "Skill"
			if guide, err := a.cfg.ReadGuide(path); err == nil {
				name = guide.Name
				summary = guide.Description
			} else {
				name = filepath.Base(filepath.Dir(path))
				summary = path
			}
		} else {
			tool := a.cfg.Tools.List[i]
			kind, name, summary = tool.Kind, tool.Name, tool.Summary
			if tool.Guide != "" {
				kind += "+Skill"
				if summary == "" {
					if guide, err := a.cfg.ReadGuide(tool.Guide); err == nil {
						summary = guide.Description
					}
				}
			}
			if summary == "" {
				if tool.Kind == "MCP" {
					summary = fmt.Sprintf("%d 个方法", len(tool.Allow))
				} else {
					summary = strings.Join(append([]string{tool.Path}, tool.Members...), ", ")
				}
			}
		}
		top := y + i - start
		bg, fg, tag := ground, text, mint
		if i == state.row {
			bg, fg, tag = active, white, white
			a.fill(x, top, w, 1, bg)
			a.put(x, top, 1, "▌", mint, bg, true)
		}
		a.put(x+2, top, 14, kind, tag, bg, false)
		a.put(x+17, top, 19, name, fg, bg, true)
		a.put(x+37, top, w-38, summary, fg, bg, false)
		row := i
		a.hits = append(a.hits, hit{x, top, w, 1, func() { state.row = row }})
	}
}

func (a *app) toolsViewerEnvironment(x, y, w int) {
	state := a.toolViewer
	items := viewerEnvironmentRows(a.cfg.Tools.Runtime)
	n := len(items)
	state.row = max(0, min(state.row, n-1))
	a.put(x+2, y, 19, "设置项", dim, ground, true)
	a.put(x+22, y, w-35, "当前值", dim, ground, true)
	a.put(x+w-12, y, 12, fmt.Sprintf("%d / %d", state.row+1, n), dim, ground, false)
	a.rule(x, y+1, w)
	y += 2
	rows := max(1, a.h-y-1)
	start := min(max(0, state.row-rows/2), max(0, n-rows))
	for i := start; i < min(n, start+rows); i++ {
		item := items[i]
		top := y + i - start
		fg, bg := text, ground
		if i == state.row {
			bg, fg = active, white
			a.fill(x, top, w, 1, bg)
			a.put(x, top, 1, "▌", mint, bg, true)
		}
		width := w - 23
		value := item.value
		if length := rw.StringWidth(value); length > width {
			value = "…" + rw.TruncateLeft(value, length-width+1, "")
		}
		a.put(x+2, top, 18, item.label, fg, bg, true)
		a.put(x+22, top, width, value, fg, bg, false)
		row := i
		a.hits = append(a.hits, hit{x, top, w, 1, func() { state.row = row }})
	}
}

func (a *app) toolViewerKey(ev *tcell.EventKey) {
	state := a.toolViewer
	key := ev.Key()
	switch key {
	case tcell.KeyEscape:
		a.closeToolsViewer()
		return
	case tcell.KeyCtrlC:
		a.quit = true
		return
	case tcell.KeyRight, tcell.KeyTab:
		a.selectToolsViewerTab(state.category + 1)
		return
	case tcell.KeyLeft, tcell.KeyBacktab:
		a.selectToolsViewerTab(state.category - 1)
		return
	}
	n := toolsViewerCount(a.cfg, state.category)
	switch key {
	case tcell.KeyUp:
		state.row--
	case tcell.KeyDown:
		state.row++
	case tcell.KeyHome:
		state.row = 0
	case tcell.KeyEnd:
		state.row = n - 1
	case tcell.KeyPgUp:
		state.row -= max(1, a.h-8)
	case tcell.KeyPgDn:
		state.row += max(1, a.h-8)
	default:
		return
	}
	state.row = max(0, min(n-1, state.row))
	a.note = ""
}

func (a *app) toolViewerMouse(ev *tcell.EventMouse) {
	switch ev.Buttons() {
	case tcell.Button1:
		x, y := ev.Position()
		for _, item := range a.hits {
			if x >= item.x && x < item.x+item.w && y >= item.y && y < item.y+item.h {
				item.fn()
				return
			}
		}
	case tcell.WheelUp:
		a.toolViewerKey(tcell.NewEventKey(tcell.KeyUp, 0, 0))
	case tcell.WheelDown:
		a.toolViewerKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
	}
}
