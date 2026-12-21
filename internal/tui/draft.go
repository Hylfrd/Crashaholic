package tui

import (
	"fmt"

	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

type draftRow struct{ start, end int }
type draftLayout struct {
	rows                 []draftRow
	row, col             int
	width, height, first int
}

// Keep offsets in the original draft. Soft wraps must never change what we send.
func layoutDraft(f editor, width, limit int) draftLayout {
	d := draftLayout{width: max(2, width)}
	start, col := 0, 0
	for i, r := range f.text {
		if r == '\n' {
			d.rows = append(d.rows, draftRow{start, i})
			start, col = i+1, 0
			continue
		}
		n := rw.RuneWidth(r)
		if col+n > d.width {
			d.rows = append(d.rows, draftRow{start, i})
			start, col = i, 0
		}
		col += n
	}
	d.rows = append(d.rows, draftRow{start, len(f.text)})
	for i, line := range d.rows {
		if line.start > f.pos {
			break
		}
		d.row = i
	}
	for _, r := range f.text[d.rows[d.row].start:f.pos] {
		d.col += rw.RuneWidth(r)
	}
	d.height = min(max(3, len(d.rows)), max(1, limit))
	d.first = min(max(0, len(d.rows)-d.height), max(0, d.row-d.height/2))
	return d
}

func (d draftLayout) position(text []rune, row, target int) int {
	line := d.rows[row]
	col := 0
	for i := line.start; i < line.end; i++ {
		col += rw.RuneWidth(text[i])
		if col > target {
			return i
		}
	}
	// The shared offset at a soft wrap belongs to the next visual line.
	if row+1 < len(d.rows) && line.end == d.rows[row+1].start {
		return line.end - 1
	}
	return line.end
}

func (a *app) draftKey(e *tcell.EventKey) bool {
	f := &a.draft
	shift := e.Modifiers()&tcell.ModShift != 0
	switch e.Key() {
	case tcell.KeyEnter:
		if e.Modifiers()&tcell.ModCtrl == 0 {
			return false
		}
		if !f.insert([]rune{'\n'}) {
			a.note = "文本过长，请作为文件添加"
		}
	case tcell.KeyUp, tcell.KeyDown, tcell.KeyHome, tcell.KeyEnd:
		d := layoutDraft(*f, a.compose.columns, 1)
		if e.Modifiers()&tcell.ModCtrl != 0 && (e.Key() == tcell.KeyHome || e.Key() == tcell.KeyEnd) {
			return false
		}
		switch e.Key() {
		case tcell.KeyHome:
			f.move(d.rows[d.row].start, shift)
		case tcell.KeyEnd:
			f.move(d.position(f.text, d.row, d.width), shift)
		default:
			step := 1
			if e.Key() == tcell.KeyUp {
				step = -1
			}
			if row := d.row + step; row >= 0 && row < len(d.rows) {
				if !a.compose.moving {
					a.compose.target = d.col
				}
				f.move(d.position(f.text, row, a.compose.target), shift)
			}
			a.compose.moving = true
			return true
		}
	default:
		a.compose.moving = false
		return false
	}
	a.compose.moving = false
	return true
}

// The chat input grows to half the screen, keeping recent messages visible.
func (a *app) drawDraft(x, w int, recipient string) int {
	extra := a.composeHeight()
	if isContestDocument(string(a.draft.text)) {
		top := a.h - 6
		a.fill(x, top, w, 4, panel)
		a.put(x+2, top, w-4, "项目 MCP 配置", mint, panel, true)
		a.put(x+2, top+2, w-4, "凭据已隐藏，Enter 本地导入，Esc 取消", white, panel, false)
		a.compose.pickCaret = nil
		return top - 1
	}
	a.compose.columns = w - 5
	d := layoutDraft(a.draft, w-5, min(a.h/2, a.h-12-extra))
	top := a.h - 4 - d.height
	a.fill(x, top, w, d.height+2, panel)
	a.put(x+2, top, w-19, "发送给 "+recipient, mint, panel, true)
	if len(d.rows) > 1 {
		counter := fmt.Sprintf("%d / %d", d.row+1, len(d.rows))
		a.put(x+w-len(counter)-2, top, len(counter), counter, dim, panel, false)
	}
	for i, line := range d.rows[d.first:min(len(d.rows), d.first+d.height)] {
		y := top + 1 + i
		if i+d.first == d.row {
			a.put(x, y, 1, "▌", mint, panel, true)
			a.screen.ShowCursor(x+2+d.col, y)
		}
		a.paintText(&a.draft, x+2, y, line.start, line.end)
	}
	if a.compose.path == nil {
		a.compose.pickCaret = func(cx, cy int, extend bool) {
			if cx >= x && cx < x+w && cy > top && cy <= top+d.height {
				row := min(len(d.rows)-1, d.first+cy-top-1)
				if d.rows[row].end <= len(a.draft.text) {
					a.draft.move(d.position(a.draft.text, row, max(0, cx-x-2)), extend)
				}
				a.compose.moving = false
			}
		}
	}
	a.drawComposer(x, w, top-extra)
	return top - extra - 1
}
