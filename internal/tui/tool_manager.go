package tui

const (
	toolAll = iota
	toolPacks
	toolCLI
	toolSkills
	toolServers
	toolEnvironment
)

var toolTabs = []string{"全部", "工具包", "命令与库", "Skills", "工具 MCP", "环境"}

func (a *app) toolManager() {
	p := &a.prefs
	w := min(118, a.w-4)
	x := (a.w - w) / 2
	a.top("工具管理", "Esc 返回主页")
	a.hits = append(a.hits, hit{a.w - 17, 0, 17, 1, a.closeTools})
	for i, label := range toolTabs {
		left, right := x+i*w/len(toolTabs), x+(i+1)*w/len(toolTabs)
		bg, fg := panel, text
		if p.category == i {
			bg, fg = active, mint
		}
		a.fill(left, 2, right-left-1, 1, bg)
		a.put(left+1, 2, right-left-2, label, fg, bg, true)
		a.hits = append(a.hits, hit{left, 2, right - left, 1, func() { a.toolTab(i) }})
	}
	if p.category == toolEnvironment {
		a.environmentView(x, 4, w)
	} else {
		a.toolView(x, 4, w)
	}
	if p.edit != nil {
		a.configDialog(x, w)
	}
}

func (a *app) toolTab(i int) {
	p := &a.prefs
	p.reader = nil
	p.row = 0
	p.category = (i + len(toolTabs)) % len(toolTabs)
	p.tools = nil
	a.note = ""
}
