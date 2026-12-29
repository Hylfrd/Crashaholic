package tui

import (
	"fmt"
	"github.com/Hylfrd/Crashaholic/internal/service"
	"maps"
	"slices"

	"github.com/gdamore/tcell/v2"
)

type sessionMenu struct {
	target session
	ids    []string
	index  int
}

func (a *app) openModels(s session) {
	if s.ID == "" || a.form != "" {
		return
	}
	menu := &sessionMenu{target: s, ids: []string{""}}
	for _, id := range slices.Sorted(maps.Keys(a.cfg.Models)) {
		if id != "" && a.cfg.Models[id].Name != "" {
			menu.ids = append(menu.ids, id)
		}
	}
	menu.index = max(0, slices.Index(menu.ids, s.Override))
	a.modelMenu = menu
	a.note = ""
}

func (a *app) modelKey(e *tcell.EventKey) {
	if a.pasted {
		return
	}
	m := a.modelMenu
	switch e.Key() {
	case tcell.KeyEscape:
		a.modelMenu = nil
	case tcell.KeyCtrlC:
		a.quit = true
	case tcell.KeyUp, tcell.KeyBacktab:
		m.index = (m.index + len(m.ids) - 1) % len(m.ids)
	case tcell.KeyDown, tcell.KeyTab:
		m.index = (m.index + 1) % len(m.ids)
	case tcell.KeyEnter:
		if err := a.backend.call(service.Request{Action: "model", Profile: m.ids[m.index], Command: service.Command{Session: m.target.ID}}, nil); err != nil {
			a.note = err.Error()
			return
		}
		a.modelMenu = nil
		a.note = "已更新当前会话模型"
		if m.target.State == "running" {
			a.note += "，下一轮生效"
		}
		a.refresh()
	}
}

func (a *app) drawModels() {
	m := a.modelMenu
	a.hits = nil
	w := min(84, a.w-6)
	n := min(len(m.ids), a.h-9)
	x, y := (a.w-w)/2, (a.h-n-6)/2
	a.fill(x, y, w, n+6, panel)
	a.put(x+2, y+1, w-4, "会话模型    "+displayRole(m.target.Role), mint, panel, true)
	first := min(max(0, m.index-n/2), len(m.ids)-n)
	for i := first; i < first+n; i++ {
		id := m.ids[i]
		role := m.target.Role
		cfg := a.cfg.WithSessionModel(role, id)
		name := modelTitle(cfg, cfg.Agents[role].Model)
		if id == "" {
			name = "default    " + name
		} else {
			name = "[" + id + "]   " + name
		}
		if id == m.target.Override {
			name = "✓ " + name
		} else {
			name = "  " + name
		}
		bg := panel
		if i == m.index {
			bg = active
		}
		row := y + 3 + i - first
		a.fill(x+1, row, w-2, 1, bg)
		a.put(x+2, row, w-14, name, white, bg, true)
		a.put(x+w-10, row, 8, fmt.Sprintf("%4d K", cfg.WindowK(role)), text, bg, false)
		a.hits = append(a.hits, hit{x + 1, row, w - 2, 1, func() { m.index = i; a.modelKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0)) }})
	}
	a.put(x+2, y+n+4, w-4, "default 跟随角色设置，切换仅影响当前会话的后续轮次", dim, panel, false)
	a.footer("↑ ↓ 选择    Enter 确认    Esc 返回", text)
}
