package tui

import (
	"maps"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

type preferences struct {
	manager   bool
	reader    *toolReader
	category  int
	tools     *toolMenu
	page, row int
	details   bool
	profile   string
	parent    string
	edit      *preference
	adding    bool
	filter    string
	pending   chan modelResponse
	checking  chan toolCheck
	cancel    func()
}

var prefTabs = []string{"运行", "角色", "模型", "比赛 MCP", "提供商"}
var prefOrder = []int{0, providerPage, 1, 3}

func (p *preferences) tab() int {
	if p.page == 2 {
		return providerPage
	}
	return p.page
}

func (p *preferences) profiles(c settings.Config) []string {
	var ids []string
	switch p.page {
	case providerPage:
		ids = slices.Sorted(maps.Keys(c.Providers))
	case 1:
		ids = roleNames
	case 2:
		for k, m := range c.Models {
			if m.ProviderID == p.parent {
				ids = append(ids, k)
			}
		}
		slices.Sort(ids)
	case 3:
		ids = slices.Sorted(maps.Keys(c.Servers))
	}
	if len(ids) == 0 {
		p.profile = ""
	} else if !slices.Contains(ids, p.profile) {
		p.profile = ids[0]
		if slices.Contains(ids, "default") {
			p.profile = "default"
		}
	}
	return ids
}

func (a *app) configView() {
	p := &a.prefs
	ids := p.profiles(a.cfg)
	fields := p.fields(a.cfg)
	p.row = min(p.row, max(0, len(fields)-1))
	w := min(a.w-6, 90)
	x, y := (a.w-w)/2, max(2, (a.h-25)/2)
	a.top("设置", "Esc 返回主页")
	for ix, i := range prefOrder {
		tab := prefTabs[i]
		left := x + ix*w/len(prefOrder)
		bg, fg := panel, text
		if i == p.tab() {
			bg, fg = active, mint
		}
		a.fill(left, y, w/len(prefOrder)-1, 1, bg)
		a.put(left+2, y, w/len(prefOrder)-4, tab, fg, bg, true)
		a.hits = append(a.hits, hit{left, y, w / len(prefOrder), 1, func() { *p = preferences{page: i} }})
	}
	y += 2
	if p.page == 1 {
		a.roleColumns(x, y, w, fields)
	} else {
		if len(ids) > 0 {
			title := p.profile
			if p.page == providerPage {
				title = providerTitle(a.cfg, p.profile)
			}
			if p.page == 2 {
				title = providerTitle(a.cfg, p.parent) + "  /  " + a.cfg.Models[p.profile].Name
			}
			a.put(x, y, w-22, title, white, ground, true)
			if len(ids) > 1 {
				a.put(x+w-21, y, 21, "[ ] 切换  P 全部", mint, ground, true)
				a.hits = append(a.hits, hit{x, y, w, 1, func() { a.configKey(tcell.NewEventKey(tcell.KeyRune, 'p', 0)) }})
			}
		} else if p.page == providerPage {
			a.put(x, y, w, "按 N 添加提供商 · 预设或自定义模型 API", mint, ground, true)
		} else if p.page == 3 {
			a.put(x, y, w, "直接粘贴比赛 MCP JSON，或按 N 添加服务", text, ground, false)
		}
		y += 1
		a.rule(x, y, w)
		y++
		step := 1
		if a.h-y >= len(fields)*2+5 {
			step = 2
		}
		for i, f := range fields {
			top := y + step*i
			bg, fg := ground, text
			if p.row == i {
				bg, fg = active, white
				a.fill(x, top, w, 1, bg)
				a.put(x, top, 1, "▌", mint, bg, true)
			}
			value := f.optionText(f.value)
			if f.display != "" {
				value = f.display
			}
			if value == "" {
				value = "—"
			}
			a.put(x+2, top, 22, f.label, fg, bg, true)
			a.put(x+26, top, w-28, value, fg, bg, false)
			a.hits = append(a.hits, hit{x, top, w, 1, func() {
				p.row = i
				a.configKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
			}})
		}

	}
	if p.edit != nil {
		a.configDialog(x, w)
		return
	}
	footer := "← → 切页   ↑ ↓ 选择   Enter 编辑   R 重载   Esc 返回"
	if p.page >= 2 {
		footer += "   N 新增"
	}
	if p.page == providerPage {
		footer = "← → 切页   [ ] 切换   Enter 编辑   N 新增   D 删除   Esc 返回"
	}
	if p.page == 2 {
		footer = "[ ] 切换模型    Enter 编辑    D 删除    Esc 返回提供商"
	}
	if p.page == 3 {
		footer = "← → 切页   Enter 编辑   N 新增   粘贴 JSON 导入   Esc 返回"
	}
	if p.page == 1 {
		footer = "← → 切页   ↑ ↓ 选择   Tab 切换左右栏   Enter 编辑   Esc 返回"
	}
	a.footer(footer, text)
}

func (a *app) configDialog(x, w int) {
	a.hits = nil
	f := a.prefs.edit
	if len(f.options) > 0 {
		a.picker(x, w)
		return
	}
	height := 7
	if f.hint != "" {
		height = 9
	}
	y := (a.h - height) / 2
	a.fill(x, y, w, height, panel)
	a.put(x, y, w, strings.Repeat("━", w), brand, panel, false)
	a.put(x+3, y+2, w-6, f.label, mint, panel, true)
	if p := &a.prefs; p.page == 3 && isContestDocument(string(a.draft.text)) {
		a.put(x+3, y+4, w-6, "已收到 MCP 配置 · 内容已隐藏", white, panel, false)
	} else if f.secret {
		a.put(x+3, y+4, w-6, strings.Repeat("•", min(w-6, len(a.draft.text))), white, panel, false)
	} else {
		a.input(x+3, y+4, w-6)
	}
	if f.hint != "" {
		a.put(x+3, y+6, w-6, f.hint, dim, panel, false)
	}
	a.footer("Enter 确认    Esc 取消", text)
}

func (a *app) configKey(e *tcell.EventKey) {
	p := &a.prefs
	k, r := e.Key(), e.Rune()
	if a.contestPasteTarget() && !a.pasted {
		if a.compose.cancel != nil {
			if k == tcell.KeyEscape {
				a.resetComposer()
				a.note = "已取消读取剪贴板"
			}
			return
		}
		if k == tcell.KeyCtrlV || k == tcell.KeyCtrlG {
			a.clipboard()
			return
		}
	}
	if p.pending != nil || p.checking != nil {
		if !a.pasted && (k == tcell.KeyEscape || k == tcell.KeyCtrlC) {
			p.cancel()
			p.pending = nil
			p.checking = nil
			p.cancel = nil
			a.note = "已取消"
		}
		return
	}
	if a.pasted {
		if a.contestPasteTarget() {
			a.pasteKey(e)
			return
		}
		if p.edit != nil && len(p.edit.options) == 0 && (k == tcell.KeyRune || k == tcell.KeyTab || k == tcell.KeyEnter) {
			a.draft.edit(e, true)
		}
		return
	}
	a.note = ""
	if k == tcell.KeyCtrlC {
		a.quit = true
		return
	}
	if f := p.edit; f != nil {
		switch {
		case k == tcell.KeyEscape:
			p.edit = nil
			p.filter = ""
			p.adding = false
			a.draft = editor{}
		case k == tcell.KeyEnter:
			v := strings.TrimSpace(string(a.draft.text))
			if p.page == 3 && (isContestDocument(v) || p.adding && strings.HasPrefix(v, "{")) {
				if !p.adding {
					a.note = "请按 Esc 返回比赛 MCP 页，直接粘贴完整配置"
					return
				}
				a.importContest(v)
				return
			}
			if len(f.options) > 0 && len(p.matches()) == 0 {
				a.note = "没有匹配项"
				return
			}
			if f.submit != nil {
				p.filter = ""
				if err := f.submit(a, v); err != nil {
					a.note = err.Error()
					return
				}
				if p.edit == f {
					p.edit = nil
				}
				if p.edit == nil {
					a.draft = editor{}
				}
				return
			}
			cfg, err := settings.Update(a.cfg, f.section, func(c *settings.Config) error { return f.set(c, v) })
			if err != nil {
				a.note = err.Error()
				return
			}
			a.cfg = cfg
			if p.adding {
				p.profile = strings.Fields(v)[0]
				p.row = 0
			}
			a.note = f.label + "已保存"
			p.filter = ""
			p.edit = nil
			p.adding = false
			a.draft = editor{}
		case len(f.options) > 0:
			a.pickKey(e)
		default:
			a.draft.edit(e, false)
		}
		return
	}
	if p.manager && a.toolKey(e) {
		return
	}
	ids := p.profiles(a.cfg)
	fields := p.fields(a.cfg)
	switch {
	case (k == tcell.KeyEscape || r == 'q') && p.page == 2:
		*p = preferences{page: providerPage, profile: p.parent}
	case k == tcell.KeyEscape || r == 'q':
		a.settings = false
	case (k == tcell.KeyTab || k == tcell.KeyBacktab) && p.page == 1:
		p.details = !p.details
		p.row = 0
		if p.details {
			p.row = 1
		}
	case k == tcell.KeyRight || k == tcell.KeyTab:
		*p = preferences{page: prefOrder[(slices.Index(prefOrder, p.tab())+1)%len(prefOrder)]}
	case k == tcell.KeyLeft || k == tcell.KeyBacktab:
		*p = preferences{page: prefOrder[(slices.Index(prefOrder, p.tab())+len(prefOrder)-1)%len(prefOrder)]}
	case p.page == 1 && !p.details && (k == tcell.KeyUp || k == tcell.KeyDown):
		delta := 1
		if k == tcell.KeyUp {
			delta = -1
		}
		p.profile = ids[(slices.Index(ids, p.profile)+len(ids)+delta)%len(ids)]
		p.row = 0
	case k == tcell.KeyUp:
		p.row = max(0, p.row-1)
	case k == tcell.KeyDown:
		p.row = min(max(0, len(fields)-1), p.row+1)
	case r == 'p' && len(ids) > 0:
		a.showEdit(preference{label: "选择" + prefTabs[p.page], options: ids, value: p.profile, submit: func(a *app, v string) error {
			a.prefs.profile = v
			a.prefs.row = 0
			return nil
		}})
		return
	case (r == '[' || r == ']') && len(ids) > 0:
		delta := 1
		if r == '[' {
			delta = -1
		}
		p.profile = ids[(slices.Index(ids, p.profile)+len(ids)+delta)%len(ids)]
	case r == 'n' && p.page == providerPage:
		a.addProvider()
		return
	case r == 'd' && (p.page == 2 || p.page == providerPage):
		a.deleteProfile()
		return
	case k == tcell.KeyEnter && p.row < len(fields) && fields[p.row].action != nil:
		fields[p.row].action(a)
		return
	case k == tcell.KeyEnter && p.row < len(fields) && (fields[p.row].set != nil || fields[p.row].submit != nil):
		p.edit = &fields[p.row]
	case (r == 'n' || r == 'N') && p.page == 3:
		f := p.newEntry()
		p.edit = &f
		p.adding = true
	case r == 'r':
		c, err := settings.Load(a.cfg.Root)
		if err != nil {
			a.note = err.Error()
			return
		}
		a.cfg = c
		a.note = "配置已重新加载"
	}
	if p.edit != nil {
		a.draft.text = []rune(p.edit.value)
		a.draft.pos = len(a.draft.text)
	}
}

func (a *app) configMouse(e *tcell.EventMouse) {
	if a.prefs.pending != nil || a.prefs.checking != nil || a.compose.cancel != nil || a.prefs.edit != nil && len(a.prefs.edit.options) == 0 {
		return
	}
	x, y := e.Position()
	switch e.Buttons() {
	case tcell.Button1:
		for _, h := range a.hits {
			if x >= h.x && x < h.x+h.w && y >= h.y && y < h.y+h.h {
				h.fn()
				return
			}
		}
	case tcell.WheelUp:
		a.configKey(tcell.NewEventKey(tcell.KeyUp, 0, 0))
	case tcell.WheelDown:
		a.configKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
	}
}

func (a *app) roleColumns(x, y, w int, fields []preference) {
	p := &a.prefs
	left := w / 5
	mid := x + left + 1
	right := mid + 2
	width := x + w - right
	a.put(x+2, y, left-1, "角色", mint, ground, true)
	a.put(right+2, y, width-3, roleLabel(p.profile)+" 设置", white, ground, true)
	a.rule(x, y+1, left)
	a.rule(right, y+1, width)
	top := y + 2
	spacing := 1
	if top+2*len(fields) <= a.h-2 {
		spacing = 2
	}
	for i := 0; i < spacing*(len(fields)-1)+1; i++ {
		a.put(mid, top+i, 1, "│", edge, ground, false)
	}
	for i, role := range roleNames {
		row := top + spacing*i
		bg, fg := ground, text
		if role == p.profile {
			bg, fg = active, white
			if p.details {
				bg, fg = panel, mint
			}
			a.fill(x, row, left, 1, bg)
			a.put(x, row, 1, "▌", mint, bg, true)
		}
		a.put(x+2, row, left-2, roleLabel(role), fg, bg, true)
		a.hits = append(a.hits, hit{x, row, left, 1, func() { p.profile = role; p.details = false; p.row = 0; a.note = "" }})
	}
	for i, f := range fields {
		row := top + spacing*i
		bg, fg := ground, text
		if p.details && i == p.row {
			bg, fg = active, white
			a.fill(right, row, width, 1, bg)
			a.put(right, row, 1, "▌", mint, bg, true)
		}
		v := f.optionText(f.value)
		if f.display != "" {
			v = f.display
		}
		if v == "" {
			v = "—"
		}
		a.put(right+2, row, 13, f.label, fg, bg, true)
		a.put(right+16, row, width-17, v, fg, bg, false)
		a.hits = append(a.hits, hit{right, row, width, 1, func() {
			p.details = true
			p.row = i
			a.configKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		}})
	}
}
