package tui

import (
	"fmt"
	"strings"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

type toolReader struct {
	title, body   string
	offset, limit int
	methods       *settings.Extension
	parent        *toolReader
}

func (a *app) openGuide(e *settings.Extension, method string) {
	r := &toolReader{title: e.Name, body: e.Problem, parent: a.prefs.reader}
	if method != "" {
		r.title = method
		if g, ok := e.MethodGuides[method]; ok {
			r.body = g.Description + "\n\n" + g.Instructions
		} else {
			r.body = "该方法沿用服务教学。"
		}
	} else if e.Skill != nil {
		r.body = e.Skill.Description + "\n\n" + e.Skill.Instructions
	} else if e.Guide != nil {
		r.title += "  ·  " + e.Guide.Name
		r.body = e.Guide.Description + "\n\n" + e.Guide.Instructions
		if c := e.Capability; c != nil {
			path := strings.Join(c.Commands, ", ")
			if len(c.Modules) > 0 {
				path = c.Python + " · import " + strings.Join(c.Modules, ", ")
			}
			r.body = path + "  " + c.Version + "\n\n" + r.body
		} else if e.Server != nil {
			r.methods = e
			r.limit = len(e.Server.Allow)
		}
	}
	a.prefs.reader = r
}

func (a *app) readTool(x, y, w int) {
	r := a.prefs.reader
	a.hits = nil
	a.put(x+1, y, w-2, r.title, white, ground, true)
	a.rule(x, y+1, w)
	n := max(1, a.h-y-4)
	if e := r.methods; e != nil {
		start := min(max(0, r.offset-n/2), max(0, r.limit+1-n))
		for i := start; i <= r.limit && i < start+n; i++ {
			line := fmt.Sprintf("服务教学 · %d 个方法", r.limit)
			if i > 0 {
				name := e.Server.Allow[i-1]
				line = name + "   " + e.MethodGuides[name].Description
			}
			bg := ground
			if i == r.offset {
				bg = active
			}
			top := y + 2 + i - start
			a.fill(x, top, w, 1, bg)
			a.put(x+2, top, w-4, line, white, bg, i == r.offset)
			a.hits = append(a.hits, hit{x, top, w, 1, func() { r.offset = i; a.readerKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0)) }})
		}
		a.footer("↑ ↓ 选择    Enter 查看教学    Esc 返回", text)
		return
	}
	rows := wrapSpans(mdRow{{r.body, mdBody}}, w-4)
	r.limit = max(0, len(rows)-n)
	r.offset = min(r.limit, r.offset)
	for i, line := range rows[r.offset:min(len(rows), r.offset+n)] {
		if len(line) > 0 {
			a.put(x+2, y+2+i, w-4, line[0].value, text, ground, false)
		}
	}
	a.footer(fmt.Sprintf("↑ ↓ 滚动    PgUp / PgDn 翻页    Esc 返回    %d / %d", min(len(rows), r.offset+n), len(rows)), text)
}

func (a *app) readerKey(ev *tcell.EventKey) {
	r := a.prefs.reader
	switch ev.Key() {
	case tcell.KeyUp:
		r.offset--
	case tcell.KeyDown:
		r.offset++
	case tcell.KeyPgUp:
		r.offset -= max(1, a.h-9)
	case tcell.KeyPgDn:
		r.offset += max(1, a.h-9)
	case tcell.KeyHome:
		r.offset = 0
	case tcell.KeyEnd:
		r.offset = r.limit
	case tcell.KeyEscape:
		a.prefs.reader = r.parent
	case tcell.KeyEnter:
		if e := r.methods; e != nil {
			if r.offset == 0 {
				a.prefs.reader = &toolReader{title: r.title, body: r.body, parent: r}
			} else {
				a.openGuide(e, e.Server.Allow[r.offset-1])
			}
		}
	}
	r.offset = min(r.limit, max(0, r.offset))
}
