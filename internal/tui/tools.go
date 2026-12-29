package tui

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func (a *app) closeTools() {
	a.prefs = preferences{}
	a.settings = false
	a.note = ""
	a.hits = nil
}

func (a *app) toolCount() int {
	if a.prefs.category == toolSkills {
		return len(a.cfg.Tools.Manuals)
	}
	if a.prefs.category == toolEnvironment {
		return len(settings.RuntimeCommands)
	}
	return len(a.cfg.Tools.List)
}

func (a *app) toolView(x, y, w int) {
	p := &a.prefs
	n := a.toolCount()
	p.row = min(p.row, max(0, n-1))
	header := "类型"
	if p.category == toolSkills {
		header = "通用 Skill"
	}
	a.put(x+2, y, 14, header, dim, ground, true)
	a.put(x+17, y, 19, "名称", dim, ground, true)
	a.put(x+37, y, w-49, "用途", dim, ground, true)
	if n > 0 {
		a.put(x+w-12, y, 12, fmt.Sprintf("%d / %d", p.row+1, n), dim, ground, false)
	}
	a.rule(x, y+1, w)
	y += 2
	if n == 0 {
		empty := "暂无工具"
		if p.category == toolSkills {
			empty = "暂无通用 Skill"
		}
		a.put(x+2, y+1, w-4, empty, dim, ground, false)
	}
	rows := max(1, a.h-y-1)
	start := min(max(0, p.row-rows/2), max(0, n-rows))
	for i := start; i < min(n, start+rows); i++ {
		var kind, name, summary string
		if p.category == toolSkills {
			path := a.cfg.Tools.Manuals[i]
			kind = "Skill"
			if g, err := a.cfg.ReadGuide(path); err == nil {
				name = g.Name
				summary = g.Description
			} else {
				name = filepath.Base(filepath.Dir(path))
				summary = path
			}
		} else {
			v := a.cfg.Tools.List[i]
			kind, name, summary = v.Kind, v.Name, v.Summary
			if v.Guide != "" {
				kind += "+Skill"
				if summary == "" {
					if g, err := a.cfg.ReadGuide(v.Guide); err == nil {
						summary = g.Description
					}
				}
			}
			if summary == "" {
				if v.Kind == "MCP" {
					summary = fmt.Sprintf("%d 个方法", len(v.Allow))
				} else {
					summary = strings.Join(append([]string{v.Path}, v.Members...), ", ")
				}
			}
		}
		top := y + i - start
		bg, fg, tag := ground, text, mint
		if i == p.row {
			bg, fg, tag = active, white, white
			a.fill(x, top, w, 1, bg)
			a.put(x, top, 1, "▌", mint, bg, true)
		}
		a.put(x+2, top, 14, kind, tag, bg, false)
		a.put(x+17, top, 19, name, fg, bg, true)
		a.put(x+37, top, w-38, summary, fg, bg, false)
		a.hits = append(a.hits, hit{x, top, w, 1, func() { p.row = i }})
	}
	a.footer(settingsFooter(true, false), text)
}

func (a *app) saveTools(edit func(*settings.Tools)) error {
	cfg, err := settings.Update(a.cfg, "tools", func(c *settings.Config) error { edit(&c.Tools); return nil })
	if err != nil {
		return err
	}
	a.cfg = cfg
	a.prefs.row = min(a.prefs.row, max(0, a.toolCount()-1))
	return nil
}

func (a *app) saveTool(index int, t settings.Tool) error {
	if err := t.Validate(); err != nil {
		return err
	}
	if err := a.cfg.CheckGuide(t.Guide, index, -1); err != nil {
		return err
	}
	err := a.saveTools(func(tools *settings.Tools) {
		if index < 0 {
			index = len(tools.List)
			tools.List = append(tools.List, t)
		} else {
			tools.List[index] = t
		}
	})
	if err == nil {
		a.prefs.form = nil
		a.prefs.row = index
		a.note = ""
	}
	return err
}

func (a *app) editManual(index int) {
	path := ""
	if index >= 0 {
		path = a.cfg.Tools.Manuals[index]
	}
	a.showEdit(preference{label: "通用 Skill 路径", value: path, hint: "SKILL.md 绝对路径或 config 内相对路径", submit: func(a *app, v string) error {
		if v == "" {
			return fmt.Errorf("请选择 SKILL.md")
		}
		if err := a.cfg.CheckGuide(v, -1, index); err != nil {
			return err
		}
		row := index
		err := a.saveTools(func(t *settings.Tools) {
			if index < 0 {
				row = len(t.Manuals)
				t.Manuals = append(t.Manuals, v)
			} else {
				t.Manuals[index] = v
			}
		})
		if err == nil {
			a.prefs.row = row
		}
		return err
	}})
}

func (a *app) toolKey(ev *tcell.EventKey) {
	p := &a.prefs
	if p.form != nil {
		a.toolFormKey(ev)
		return
	}
	n := a.toolCount()
	k, r := ev.Key(), unicode.ToLower(ev.Rune())
	switch k {
	case tcell.KeyRight, tcell.KeyTab:
		a.toolTab(p.category + 1)
		return
	case tcell.KeyLeft, tcell.KeyBacktab:
		a.toolTab(p.category - 1)
		return
	case tcell.KeyEscape:
		a.closeTools()
		return
	case tcell.KeyUp:
		p.row--
	case tcell.KeyDown:
		p.row++
	case tcell.KeyHome:
		p.row = 0
	case tcell.KeyEnd:
		p.row = n - 1
	case tcell.KeyPgUp:
		p.row -= max(1, a.h-8)
	case tcell.KeyPgDn:
		p.row += max(1, a.h-8)
	}
	p.row = max(0, min(n-1, p.row))
	if p.category == toolEnvironment {
		if k == tcell.KeyRune && r == 'd' {
			a.detectEnvironment()
		} else if k == tcell.KeyEnter {
			a.editEnvironment(p.row)
		}
		return
	}
	if r == 'n' || k == tcell.KeyEnter && n > 0 {
		i := p.row
		if r == 'n' {
			i = -1
		}
		if p.category == toolSkills {
			a.editManual(i)
		} else {
			a.editTool(i)
		}
	}
	if r == 'd' && n > 0 {
		i, manual := p.row, p.category == toolSkills
		var name string
		if manual {
			name = filepath.Base(filepath.Dir(a.cfg.Tools.Manuals[i]))
		} else {
			name = a.cfg.Tools.List[i].Name
		}
		a.showEdit(preference{label: "删除登记 · " + name, options: []string{"取消", "删除"}, value: "取消", submit: func(a *app, v string) error {
			if v != "删除" {
				return nil
			}
			return a.saveTools(func(t *settings.Tools) {
				if manual {
					t.Manuals = slices.Delete(t.Manuals, i, i+1)
				} else {
					t.List = slices.Delete(t.List, i, i+1)
				}
			})
		}})
	}
}
