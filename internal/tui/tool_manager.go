package tui

const (
	toolList = iota
	toolSkills
	toolEnvironment
)

var toolTabs = []string{"工具列表", "Skills", "环境"}

func (a *app) toolManager() {
	p := &a.prefs
	w := min(120, a.w-4)
	x := (a.w - w) / 2
	a.top("工具管理", "")
	if p.form != nil {
		a.toolFormView(x, 2, w)
	} else {
		for i, label := range toolTabs {
			left, right := x+i*w/len(toolTabs), x+(i+1)*w/len(toolTabs)
			bg, fg := panel, text
			if i == p.category {
				bg, fg = active, mint
			}
			a.fill(left, 2, right-left-1, 1, bg)
			a.put(left+2, 2, right-left-3, label, fg, bg, true)
			a.hits = append(a.hits, hit{left, 2, right - left, 1, func() { a.toolTab(i) }})
		}
		if p.category == toolEnvironment {
			a.environmentView(x, 4, w)
		} else {
			a.toolView(x, 4, w)
		}
	}
	if p.edit != nil {
		a.configDialog(x, w)
	}
}

func (a *app) toolTab(i int) {
	a.prefs.category = (i + len(toolTabs)) % len(toolTabs)
	a.prefs.row = 0
	a.note = ""
}
