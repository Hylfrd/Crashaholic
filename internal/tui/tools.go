package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func (a *app) closeTools() {
	if a.prefs.cancel != nil {
		a.prefs.cancel()
	}
	a.prefs = preferences{}
	a.settings = false
	a.note = ""
	a.hits = nil
}

type toolLine struct {
	pack  *settings.Bundle
	entry *settings.Extension
}
type toolMenu struct {
	environment *toolEnvironmentSnapshot
	lines       []toolLine
	found       map[string]settings.Availability
}

func (a *app) toolList() *toolMenu {
	p := &a.prefs
	if p.tools == nil {
		m := &toolMenu{}
		for _, b := range a.cfg.Bundles() {
			if b.File == settings.LocalTools && len(b.Entries) == 0 && b.Problem == "" {
				continue
			}
			if p.category == toolAll || p.category == toolPacks {
				m.lines = append(m.lines, toolLine{pack: &b})
			}
			for _, item := range b.Entries {
				if p.category != toolAll && !(p.category == toolSkills && item.Kind == "Skill" || p.category == toolServers && item.Kind == "MCP" || (p.category == toolCLI || p.category == toolEnvironment) && item.Capability != nil) {
					continue
				}
				m.lines = append(m.lines, toolLine{&b, &item})
			}
		}
		p.row = min(p.row, max(0, len(m.lines)-1))
		p.tools = m
	}
	return p.tools
}
func (a *app) toolView(x, y, w int) {
	if a.prefs.reader != nil {
		a.readTool(x, y, w)
		return
	}
	m := a.toolList()
	row := a.prefs.row
	titles := []string{"已登记的工具与技能", "工具包 · 导入后可在各分类单独启停", "可执行命令和 Python 模块", "通用手册", "工具 MCP"}
	a.put(x+1, y, w-15, fmt.Sprintf("%s   %d", titles[a.prefs.category], len(m.lines)), white, ground, true)
	a.put(x+w-14, y, 14, "N 添加工具", mint, ground, true)
	a.hits = append(a.hits, hit{x + w - 14, y, 14, 1, a.addTool})
	a.rule(x, y+1, w)
	y += 2
	if len(m.lines) == 0 {
		a.put(x+2, y+1, w-4, "此分类暂无条目。按 N 添加，或在工具包中导入 tools.toml。", dim, ground, false)
		a.footer("N 添加   R 重载   ← → 分类   Esc 返回主页", text)
		return
	}
	n := max(1, a.h-y-3)
	start := min(max(0, row-n/2), max(0, len(m.lines)-n))
	for i := start; i < min(start+n, len(m.lines)); i++ {
		t := m.lines[i]
		b, e := t.pack, t.entry
		top := y + i - start
		kind, name, desc, status := "工具包", b.ID, b.Version, fmt.Sprintf("%d 项", len(b.Entries))
		disabled := slices.Contains(a.cfg.Tools.Disabled, b.ID)
		if e != nil {
			kind, name, desc, status = e.Kind, e.Name, e.Description, "已登记"
			disabled = e.Disabled
			if e.Server != nil {
				mode := "按需加载"
				if e.Server.Exposure == "direct" {
					mode = "直接展示"
				}
				desc += " · " + mode
			}
			if e.Guide != nil {
				status = "带教学"
			}
			if e.Skill != nil {
				status = "通用手册"
			}
			if e.Problem != "" {
				status = "配置异常"
				desc = e.Problem
			}
			if f, ok := m.found[e.Key]; ok {
				status = fmt.Sprintf("可见 %d/%d", len(f.Found), len(f.Found)+len(f.Missing))
			}
		}
		if disabled {
			status = "已禁用"
		}
		if b.Problem != "" {
			name, desc, status = b.File, b.Problem, "配置异常"
		}
		bg, fg := ground, text
		if e == nil {
			bg, fg = panel, mint
		}
		if i == row {
			bg, fg = active, white
		}
		a.fill(x, top, w, 1, bg)
		if i == row {
			a.put(x, top, 1, "▌", mint, bg, true)
		}
		a.put(x+2, top, 8, kind, fg, bg, true)
		a.put(x+11, top, 22, name, fg, bg, true)
		a.put(x+34, top, w-47, desc, fg, bg, false)
		color := green
		if disabled {
			color = dim
		} else if b.Problem != "" || e != nil && (e.Problem != "" || len(m.found[e.Key].Missing) > 0) {
			color = gold
		} else if status == "已登记" {
			color = text
		}
		a.put(x+w-12, top, 12, status, color, bg, false)
		a.hits = append(a.hits, hit{x, top, w, 1, func() { a.prefs.row = i }})
	}
	l := m.lines[row]
	if e := l.entry; e != nil && e.Server != nil && a.prefs.category == toolServers && len(m.lines)+3 < n {
		sy := y + len(m.lines) + 1
		a.put(x+2, sy, w-4, "方法  ·  "+e.Name, mint, ground, true)
		for i, name := range e.Server.Allow {
			if sy+1+i >= a.h-3 {
				break
			}
			label := name
			if g, ok := e.MethodGuides[name]; ok {
				label += "    " + g.Description
			}
			a.put(x+3, sy+1+i, w-5, label, text, ground, false)
			a.hits = append(a.hits, hit{x, sy + i + 1, w, 1, func() { a.openGuide(e, name) }})
		}
	}
	hint := "Enter 详情"
	if l.entry != nil && l.entry.Skill != nil {
		hint = "Enter 正文"
	}
	if l.entry != nil && l.entry.Server != nil {
		hint = "Enter 方法"
	}
	if l.entry != nil && l.entry.Capability != nil {
		hint = "Enter 教学"
	}
	if l.pack.File == settings.LocalTools && l.entry != nil {
		hint += "   E 编辑"
	}
	a.put(x+1, a.h-2, w-2, fmt.Sprintf("%d / %d   %s    V 检查    R 重载", row+1, len(m.lines), hint), mint, ground, false)
	a.footer("N 添加   空格 启停   D 移除   ← → 切页   Esc 主页", text)
}

func (a *app) saveTools(edit func(*settings.Tools)) error {
	c, err := settings.Update(a.cfg, "tools", func(cfg *settings.Config) error { edit(&cfg.Tools); return nil })
	if err == nil {
		a.cfg = c
		a.prefs.tools = nil
		a.note = "已保存，后台服务重启后生效"
	}
	return err
}

func (a *app) toolKey(ev *tcell.EventKey) bool {
	p := &a.prefs
	if p.reader != nil {
		a.readerKey(ev)
		return true
	}
	switch ev.Key() {
	case tcell.KeyRight, tcell.KeyTab:
		a.toolTab(p.category + 1)
		return true
	case tcell.KeyLeft, tcell.KeyBacktab:
		a.toolTab(p.category - 1)
		return true
	case tcell.KeyEscape:
		a.closeTools()
		return true
	}
	if ev.Rune() == 'q' {
		a.closeTools()
		return true
	}
	if ev.Rune() == 'r' || ev.Rune() == 'R' {
		cfg, err := settings.Load(a.cfg.Root)
		if err != nil {
			a.note = err.Error()
		} else {
			a.cfg = cfg
			p.tools = nil
			a.note = "已重载工具清单"
		}
		return true
	}
	if p.category == toolEnvironment {
		a.environmentKey(ev)
		return true
	}
	m := a.toolList()
	switch ev.Key() {
	case tcell.KeyDown:
		p.row = min(max(len(m.lines)-1, 0), p.row+1)
		return true
	case tcell.KeyUp:
		p.row = max(0, p.row-1)
		return true
	case tcell.KeyPgDn:
		p.row = min(max(len(m.lines)-1, 0), p.row+10)
		return true
	case tcell.KeyPgUp:
		p.row = max(0, p.row-10)
		return true
	}
	if ev.Rune() == 'n' {
		a.addTool()
		return true
	}
	if len(m.lines) == 0 {
		return true
	}
	l := m.lines[p.row]
	e, b := l.entry, l.pack
	key := b.ID
	if e != nil {
		key = e.Key
	}
	if ev.Rune() == 'd' {
		if b.File == settings.LocalTools && e == nil || b.File != settings.LocalTools && e != nil {
			a.note = "整包请在包名行移除，手动条目请逐项移除。也可按空格禁用。"
			return true
		}
		a.confirmTool("移除 "+key+" 的引用？", func() error {
			if e != nil {
				return a.saveToolRow(b.Package, e, nil)
			}
			return a.saveTools(func(t *settings.Tools) {
				t.ExtensionFiles = slices.DeleteFunc(t.ExtensionFiles, func(s string) bool { return s == b.File })
				t.Disabled = slices.DeleteFunc(t.Disabled, func(s string) bool { return s == key || strings.HasPrefix(s, key+"/") })
			})
		})
		return true
	}
	if b.Problem != "" {
		a.note = b.Problem
		return true
	}
	switch {
	case ev.Rune() == ' ':
		if e != nil && slices.Contains(a.cfg.Tools.Disabled, b.ID) {
			a.note = "请先启用所在工具包"
			return true
		}
		if err := a.saveTools(func(t *settings.Tools) {
			if i := slices.Index(t.Disabled, key); i < 0 {
				t.Disabled = append(t.Disabled, key)
			} else {
				t.Disabled = slices.Delete(t.Disabled, i, i+1)
			}
		}); err != nil {
			a.note = err.Error()
		}
	case ev.Rune() == 'v':
		a.checkTools(e)
	case ev.Rune() == 'e' && b.File == settings.LocalTools && e != nil:
		a.editTool(b.Package, e, e.Kind)
	case ev.Key() == tcell.KeyEnter:
		if e == nil {
			a.prefs.reader = &toolReader{title: b.ID + " · " + b.Version, body: b.File + "\n" + b.Problem}
			for _, item := range b.Entries {
				a.prefs.reader.body += "\n" + item.Kind + "  " + item.Name + " · " + item.Description
			}
		} else {
			a.openGuide(e, "")
		}
	}
	return true
}

func (a *app) confirmTool(title string, ok func() error) {
	a.showEdit(preference{label: title, options: []string{"取消", "确认"}, value: "取消", submit: func(a *app, v string) error {
		if v == "确认" {
			return ok()
		}
		return nil
	}})
}
