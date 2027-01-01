package tui

import (
	"maps"
	"slices"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

type preferences struct {
	page, row int
	offset    int
	profile   string
	edit      *preference
	adding    bool
	filter    string
	pending   chan modelResponse
	cancel    func()
	auth      contestAuthorization
}

const (
	searchPage = 5
	apiPage    = 6
	sdkPage    = 7
)

var prefTabs = []string{"运行", "角色", "模型", "比赛 MCP", "提供商", "搜索", "比赛 API", "比赛 SDK"}
var prefOrder = []int{0, providerPage, 1, 3, apiPage, sdkPage, searchPage}

func competitionPage(page int) bool { return page == 3 || page == apiPage || page == sdkPage }

func (p *preferences) tab() int {
	return p.page
}

func (p *preferences) profiles(c settings.Config) []string {
	var ids []string
	switch p.page {
	case providerPage:
		ids = slices.Sorted(maps.Keys(c.Providers))
	case 3:
		ids = slices.Sorted(maps.Keys(c.Servers))
	case apiPage:
		ids = slices.Sorted(maps.Keys(c.APIs))
	case sdkPage:
		ids = slices.Sorted(maps.Keys(c.SDKs))
	case searchPage:
		ids = []string{"deepseek"}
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

func (p *preferences) pageFields(cfg settings.Config, ids []string) []preference {
	return p.fields(cfg)
}

func (a *app) configView() {
	p := &a.prefs
	if p.auth.events != nil {
		a.drawAuthorization()
		return
	}
	ids := p.profiles(a.cfg)
	fields := p.pageFields(a.cfg, ids)
	p.row = settleRow(fields, p.row)
	w := min(a.w-6, 126)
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
		tabWidth := w / len(prefOrder)
		padding := max(0, (tabWidth-rw.StringWidth(tab))/2)
		a.put(left+padding, y, tabWidth-padding, tab, fg, bg, true)
		a.hits = append(a.hits, hit{left, y, w / len(prefOrder), 1, func() { *p = preferences{page: i} }})
	}
	y += 2
	if p.page != 1 {
		if len(ids) > 0 {
			title := p.profile
			titleWidth := w
			switch p.page {
			case 3:
				if len(ids) > 1 {
					titleWidth -= 16
					a.put(x+w-14, y, 14, "[ ] 切换 MCP", mint, ground, false)
				}
			case apiPage:
				if len(ids) > 1 {
					titleWidth -= 16
					a.put(x+w-14, y, 14, "[ ] 切换 API", mint, ground, false)
				}
			case sdkPage:
				if len(ids) > 1 {
					titleWidth -= 16
					a.put(x+w-14, y, 14, "[ ] 切换 SDK", mint, ground, false)
				}
			case providerPage:
				title = providerTitle(a.cfg, p.profile)
				if len(ids) > 1 {
					titleWidth -= 18
					a.put(x+w-18, y, 18, "[ ] 切换 提供商", mint, ground, false)
				}
			case searchPage:
				title = "网络搜索"
			}
			a.put(x, y, titleWidth, title, white, ground, true)
		} else if p.page == providerPage {
			a.put(x, y, w, "按 N 添加提供商 · 预设或自定义模型 API", mint, ground, true)
		} else if p.page == 3 {
			a.put(x, y, w, "直接粘贴比赛 MCP JSON，或按 N 添加服务", text, ground, false)
		} else if p.page == apiPage {
			a.put(x, y, w, "按 N 添加比赛 API · 地址与 Token 分开保存", text, ground, false)
		} else if p.page == sdkPage {
			a.put(x, y, w, "按 N 添加比赛 SDK · 使用本机 Python 环境", text, ground, false)
		} else {
			a.put(x, y, w, "运行设置", white, ground, true)
		}
		a.rule(x, y+1, w)
		y += 2
	}
	a.drawPreferences(x, y, w, fields)
	if p.edit != nil {
		a.configDialog(x, w)
		return
	}
	canAdd := p.page == providerPage || competitionPage(p.page)
	canDelete := canAdd && p.profile != ""
	a.footer(settingsFooter(canAdd, canDelete), text)
}

func settingsFooter(canAdd, canDelete bool) string {
	footer := "←→ 切页   Enter 编辑"
	if canAdd {
		footer += "   N 新增"
	}
	if canDelete {
		footer += "   Del 删除"
	}
	return footer + "   Esc 返回"
}

func (a *app) drawPreferences(x, y, w int, fields []preference) {
	p := &a.prefs
	room := a.h - 1 - y
	const step = 2
	visible := max(1, (room+1)/step)
	p.offset = max(0, min(p.offset, len(fields)-visible, p.row))
	if p.row >= p.offset+visible {
		p.offset = p.row - visible + 1
	}
	// When scrolling upward, keep the selected field's role in view.
	for i := p.row - 1; i >= 0; i-- {
		if fields[i].heading {
			p.offset = max(p.row-visible+1, min(p.offset, i))
			break
		}
	}
	for i := p.offset; i < min(len(fields), p.offset+visible); i++ {
		f := fields[i]
		top := y + step*(i-p.offset)
		if f.heading {
			a.put(x+2, top, w-4, f.label, mint, ground, true)
			continue
		}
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
		a.put(x+4, top, 20, f.label, fg, bg, true)
		a.put(x+26, top, w-28, value, fg, bg, false)
		a.hits = append(a.hits, hit{x, top, w, 1, func() {
			p.row = i
			a.configKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		}})
	}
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
	if p.auth.events != nil {
		if !a.pasted {
			switch {
			case k == tcell.KeyEscape || k == tcell.KeyCtrlC:
				p.auth.close()
				a.note = "已取消 OAuth 授权"
			case r == 'c' || r == 'C':
				p.auth.copyLink(copyText)
			}
		}
		return
	}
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
	if p.pending != nil {
		if !a.pasted && (k == tcell.KeyEscape || k == tcell.KeyCtrlC) {
			p.cancel()
			p.pending = nil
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
	ids := p.profiles(a.cfg)
	fields := p.pageFields(a.cfg, ids)
	p.row = settleRow(fields, p.row)
	switch {
	case k == tcell.KeyEscape || r == 'q':
		a.settings = false
	case k == tcell.KeyRight:
		*p = preferences{page: prefOrder[(slices.Index(prefOrder, p.tab())+1)%len(prefOrder)]}
	case k == tcell.KeyLeft:
		*p = preferences{page: prefOrder[(slices.Index(prefOrder, p.tab())+len(prefOrder)-1)%len(prefOrder)]}
	case k == tcell.KeyUp:
		p.row = moveRow(fields, p.row, -1)
	case k == tcell.KeyDown:
		p.row = moveRow(fields, p.row, 1)
	case (competitionPage(p.page) || p.page == providerPage) && len(ids) > 1 && (r == '[' || r == ']'):
		step := 1
		if r == '[' {
			step = -1
		}
		p.profile = ids[(slices.Index(ids, p.profile)+step+len(ids))%len(ids)]
		p.row = settleRow(p.fields(a.cfg), p.row)
	case (r == 'n' || r == 'N') && p.page == providerPage:
		a.addProvider()
		return
	case k == tcell.KeyEnter && p.row < len(fields) && fields[p.row].action != nil:
		fields[p.row].action(a)
		return
	case k == tcell.KeyEnter && p.row < len(fields) && (fields[p.row].set != nil || fields[p.row].submit != nil):
		p.edit = &fields[p.row]
	case (r == 'n' || r == 'N') && competitionPage(p.page):
		f := p.newEntry()
		p.edit = &f
		p.adding = true
	case k == tcell.KeyDelete && p.page == providerPage && p.profile != "":
		a.deleteProvider(p.profile)
		return
	case k == tcell.KeyDelete && p.page == 3 && p.profile != "":
		a.deleteContest(p.profile)
		return
	case k == tcell.KeyDelete && p.page == apiPage && p.profile != "":
		a.deletePlatformProfile(settings.AccessAPI, p.profile)
		return
	case k == tcell.KeyDelete && p.page == sdkPage && p.profile != "":
		a.deletePlatformProfile(settings.AccessSDK, p.profile)
		return
	}
	if p.edit != nil {
		a.draft.text = []rune(p.edit.value)
		a.draft.pos = len(a.draft.text)
	}
}

func (a *app) configMouse(e *tcell.EventMouse) {
	if a.prefs.pending != nil || a.compose.cancel != nil || a.prefs.edit != nil && len(a.prefs.edit.options) == 0 {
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
