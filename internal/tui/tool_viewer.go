package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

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
	detail        bool
	detailScroll  int
}

type viewerEnvironmentRow struct {
	label, value, detail string
}

type viewerDetailLine struct {
	text  string
	label bool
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
		return []viewerEnvironmentRow{{label: "状态", value: "未配置固定运行环境", detail: "未配置固定运行环境"}}
	}
	sandbox := "未启用"
	if runtime.Sandbox {
		sandbox = "启用"
	}
	pathValue := "—"
	if len(runtime.Path) > 0 {
		pathValue = fmt.Sprintf("%d 个目录", len(runtime.Path))
	}
	return []viewerEnvironmentRow{
		{label: "平台档案", value: valueOrDash(runtime.Platform), detail: valueOrDash(runtime.Platform)},
		{label: "数据根目录", value: valueOrDash(runtime.DataRoot), detail: valueOrDash(runtime.DataRoot)},
		{label: "应用根目录", value: valueOrDash(runtime.AppRoot), detail: valueOrDash(runtime.AppRoot)},
		{label: "运行目录", value: valueOrDash(runtime.Dir), detail: valueOrDash(runtime.Dir)},
		{label: "Shell", value: valueOrDash(runtime.Shell), detail: valueOrDash(runtime.Shell)},
		{label: "Python", value: valueOrDash(runtime.Python), detail: valueOrDash(runtime.Python)},
		{label: "沙盒启动器", value: valueOrDash(runtime.Launcher), detail: valueOrDash(runtime.Launcher)},
		{label: "沙盒", value: sandbox, detail: sandbox},
		{label: "PATH", value: pathValue, detail: valueOrDash(strings.Join(runtime.Path, "\n"))},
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
	if state.detail {
		a.toolsViewerDetail(x, w)
		return
	}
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
	a.footer("←→ 切页   Enter 查看   Esc 返回", text)
}

func (a *app) selectToolsViewerTab(category int) {
	state := a.toolViewer
	state.category = (category + len(toolsViewerTabs)) % len(toolsViewerTabs)
	state.row = 0
	state.detail = false
	state.detailScroll = 0
	a.note = ""
}

func (a *app) openToolsViewerDetail() {
	state := a.toolViewer
	n := toolsViewerCount(a.cfg, state.category)
	if n == 0 {
		return
	}
	state.row = max(0, min(state.row, n-1))
	state.detail = true
	state.detailScroll = 0
	a.note = ""
}

func (a *app) closeToolsViewerDetail() {
	state := a.toolViewer
	state.detail = false
	state.detailScroll = 0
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
	if state.detail {
		switch key {
		case tcell.KeyEscape:
			a.closeToolsViewerDetail()
		case tcell.KeyCtrlC:
			a.quit = true
		case tcell.KeyUp:
			state.detailScroll--
		case tcell.KeyDown:
			state.detailScroll++
		case tcell.KeyHome:
			state.detailScroll = 0
		case tcell.KeyEnd:
			state.detailScroll = a.toolsViewerDetailMaxScroll()
		case tcell.KeyPgUp:
			state.detailScroll -= max(1, a.h-8)
		case tcell.KeyPgDn:
			state.detailScroll += max(1, a.h-8)
		}
		state.detailScroll = max(0, min(state.detailScroll, a.toolsViewerDetailMaxScroll()))
		a.note = ""
		return
	}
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
	case tcell.KeyEnter:
		a.openToolsViewerDetail()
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

func (a *app) toolsViewerDetailMaxScroll() int {
	w := min(120, a.w-4)
	lines := a.toolsViewerDetailLines(w)
	visible := max(1, a.h-5)
	return max(0, len(lines)-visible)
}

func (a *app) toolsViewerDetailTitle() string {
	state := a.toolViewer
	switch state.category {
	case viewerSkills:
		if state.row < 0 || state.row >= len(a.cfg.Tools.Manuals) {
			return "Skill"
		}
		path := a.cfg.Tools.Manuals[state.row]
		if guide, err := a.cfg.ReadGuide(path); err == nil {
			return "Skill · " + guide.Name
		}
		return "Skill · " + filepath.Base(filepath.Dir(path))
	case viewerEnvironment:
		items := viewerEnvironmentRows(a.cfg.Tools.Runtime)
		if state.row < 0 || state.row >= len(items) {
			return "环境"
		}
		return "环境 · " + items[state.row].label
	default:
		if state.row < 0 || state.row >= len(a.cfg.Tools.List) {
			return "工具"
		}
		return "工具 · " + a.cfg.Tools.List[state.row].Name
	}
}

func (a *app) toolsViewerDetail(x, w int) {
	state := a.toolViewer
	lines := a.toolsViewerDetailLines(w)
	visible := max(1, a.h-5)
	state.detailScroll = max(0, min(state.detailScroll, max(0, len(lines)-visible)))
	a.put(x, 2, w-24, "详情 · "+a.toolsViewerDetailTitle(), white, ground, true)
	if len(lines) > 0 {
		end := min(len(lines), state.detailScroll+visible)
		a.put(x+w-21, 2, 21, fmt.Sprintf("%d–%d / %d", state.detailScroll+1, end, len(lines)), dim, ground, false)
	}
	a.rule(x, 3, w)
	if len(lines) == 0 {
		a.put(x+2, 5, w-4, "暂无详细内容", dim, ground, false)
	} else {
		for i := state.detailScroll; i < min(len(lines), state.detailScroll+visible); i++ {
			line := lines[i]
			fg, bold := text, false
			if line.label {
				fg, bold = mint, true
			}
			a.put(x+2, 4+i-state.detailScroll, w-4, line.text, fg, ground, bold)
		}
	}
	a.footer("↑↓ 滚动   Esc 返回", text)
}

func (a *app) toolsViewerDetailLines(width int) []viewerDetailLine {
	state := a.toolViewer
	var lines []viewerDetailLine
	switch state.category {
	case viewerSkills:
		if state.row < 0 || state.row >= len(a.cfg.Tools.Manuals) {
			return nil
		}
		path := a.cfg.Tools.Manuals[state.row]
		resolved := a.cfg.GuidePath(path)
		if resolved != path {
			lines = appendViewerDetailField(lines, "配置值", path, width)
		}
		lines = appendViewerDetailField(lines, "完整路径", resolved, width)
		guide, err := a.cfg.ReadGuide(path)
		if err != nil {
			lines = appendViewerDetailField(lines, "读取错误", err.Error(), width)
			break
		}
		lines = appendViewerDetailField(lines, "名称", guide.Name, width)
		lines = appendViewerDetailField(lines, "描述", guide.Description, width)
		lines = appendViewerDetailField(lines, "正文", guide.Instructions, width)
	case viewerEnvironment:
		items := viewerEnvironmentRows(a.cfg.Tools.Runtime)
		if state.row < 0 || state.row >= len(items) {
			return nil
		}
		item := items[state.row]
		lines = appendViewerDetailField(lines, "设置项", item.label, width)
		if item.label == "PATH" {
			count := 0
			if a.cfg.Tools.Runtime != nil {
				count = len(a.cfg.Tools.Runtime.Path)
			}
			lines = appendViewerDetailField(lines, "目录数量", fmt.Sprintf("%d", count), width)
			lines = appendViewerDetailField(lines, "完整 PATH", item.detail, width)
		} else {
			lines = appendViewerDetailField(lines, "当前值", item.detail, width)
		}
	default:
		if state.row < 0 || state.row >= len(a.cfg.Tools.List) {
			return nil
		}
		tool := a.cfg.Tools.List[state.row]
		lines = appendViewerDetailField(lines, "类型", tool.Kind, width)
		lines = appendViewerDetailField(lines, "名称", tool.Name, width)
		switch tool.Kind {
		case "CLI":
			lines = appendViewerDetailField(lines, "命令路径", tool.Path, width)
			if len(tool.Members) > 0 {
				lines = appendViewerDetailField(lines, "其他入口", strings.Join(tool.Members, "\n"), width)
			}
		case "Python":
			lines = appendViewerDetailField(lines, "模块", tool.Path, width)
			if tool.Python != "" {
				lines = appendViewerDetailField(lines, "解释器", tool.Python, width)
			}
		case "MCP":
			serviceLabel := "服务程序"
			if strings.HasPrefix(tool.Path, "http://") || strings.HasPrefix(tool.Path, "https://") {
				serviceLabel = "服务地址"
			}
			lines = appendViewerDetailField(lines, serviceLabel, tool.Path, width)
			if len(tool.Args) > 0 {
				lines = appendViewerDetailField(lines, "启动参数", strings.Join(tool.Args, "\n"), width)
			}
			if len(tool.Allow) > 0 {
				lines = appendViewerDetailField(lines, "允许的方法", strings.Join(tool.Allow, "\n"), width)
			}
			if tool.TokenEnv != "" {
				lines = appendViewerDetailField(lines, "令牌变量", tool.TokenEnv, width)
			}
			if tool.Exposure != "" {
				lines = appendViewerDetailField(lines, "展示方式", tool.Exposure, width)
			}
			if tool.Lifetime != "" {
				lines = appendViewerDetailField(lines, "进程生命周期", tool.Lifetime, width)
			}
		}
		lines = appendViewerDetailField(lines, "用途", tool.Summary, width)
		if tool.Guide != "" {
			lines = appendViewerDetailField(lines, "绑定 Skill", a.cfg.GuidePath(tool.Guide), width)
			if guide, err := a.cfg.ReadGuide(tool.Guide); err == nil {
				lines = appendViewerDetailField(lines, "Skill 名称", guide.Name, width)
				lines = appendViewerDetailField(lines, "Skill 描述", guide.Description, width)
				lines = appendViewerDetailField(lines, "Skill 正文", guide.Instructions, width)
			} else {
				lines = appendViewerDetailField(lines, "Skill 读取错误", err.Error(), width)
			}
		}
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1].text) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func appendViewerDetailField(lines []viewerDetailLine, label, value string, width int) []viewerDetailLine {
	lines = append(lines, viewerDetailLine{text: label, label: true})
	if strings.TrimSpace(value) == "" {
		value = "—"
	}
	for _, line := range wrapViewerText(value, max(1, width-6)) {
		lines = append(lines, viewerDetailLine{text: "  " + line})
	}
	return append(lines, viewerDetailLine{})
}

func wrapViewerText(text string, width int) []string {
	width = max(1, width)
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.ReplaceAll(text, "\t", "    ")
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' {
			return ' '
		}
		return r
	}, text)
	var lines []string
	for _, paragraph := range strings.Split(text, "\n") {
		var line strings.Builder
		used := 0
		for _, r := range paragraph {
			cell := rw.RuneWidth(r)
			if cell < 0 {
				cell = 0
			}
			if used > 0 && used+cell > width {
				lines = append(lines, line.String())
				line.Reset()
				used = 0
			}
			line.WriteRune(r)
			used += cell
		}
		lines = append(lines, line.String())
	}
	return lines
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
