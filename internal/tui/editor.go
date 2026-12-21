package tui

import (
	"slices"
	"unicode"

	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

type editState struct {
	text        []rune
	pos, anchor int
	selecting   bool
}
type editor struct {
	editState
	undo, redo []editState
}

func (a *app) editShortcut(e *tcell.EventKey) bool {
	f := &a.draft
	if a.form == "chat" && (e.Key() == tcell.KeyCtrlC || e.Key() == tcell.KeyCtrlX) && a.contestDraft() {
		a.note = "配置输入不支持复制或剪切"
		return true
	}
	if a.settings {
		if a.prefs.edit != nil && a.prefs.edit.secret && (e.Key() == tcell.KeyCtrlC || e.Key() == tcell.KeyCtrlX) {
			a.note = "密钥输入不支持复制或剪切"
			return true
		}
		if a.prefs.edit == nil || len(a.prefs.edit.options) > 0 {
			return false
		}
	} else if a.form == "" {
		return false
	} else if a.compose.path != nil {
		f = a.compose.path
	}
	lo, hi := f.selection()
	switch e.Key() {
	case tcell.KeyEscape:
		if lo == hi {
			return false
		}
		f.selecting = false
		a.note = ""
	case tcell.KeyCtrlC, tcell.KeyCtrlX:
		if lo == hi {
			if e.Key() == tcell.KeyCtrlX {
				return false
			}
			a.note = "请先选择文本"
			return true
		}
		if err := copyText(a.ctx, string(f.text[lo:hi])); err != nil {
			a.note = "无法写入系统剪贴板，已保留原文"
		} else if e.Key() == tcell.KeyCtrlX {
			f.replace(lo, hi, nil)
			if f == a.compose.path {
				a.completePath()
			}
			a.note = "已剪切"
		} else {
			a.note = "已复制"
		}
	default:
		return false
	}
	return true
}

func (f *editor) selection() (int, int) {
	if !f.selecting {
		return f.pos, f.pos
	}
	return min(f.anchor, f.pos), max(f.anchor, f.pos)
}

func (f *editor) move(to int, extend bool) {
	if extend && !f.selecting {
		f.anchor = f.pos
	}
	f.selecting = extend
	f.pos = to
}

func (f *editor) replace(lo, hi int, insert []rune) bool {
	if len(f.text)+len(insert)-(hi-lo) > 16384 {
		return false
	}
	if lo == hi && len(insert) == 0 {
		return true
	}
	// Each state owns immutable text, so undo can restore both caret and selection.
	f.undo = append(f.undo, f.editState)
	if len(f.undo) > 64 {
		f.undo = slices.Delete(f.undo, 0, 1)
	}
	f.redo = nil
	next := make([]rune, 0, len(f.text)+len(insert)-(hi-lo))
	next = append(next, f.text[:lo]...)
	next = append(next, insert...)
	f.editState = editState{text: append(next, f.text[hi:]...), pos: lo + len(insert)}
	return true
}

func (f *editor) insert(s []rune) bool {
	lo, hi := f.selection()
	return f.replace(lo, hi, s)
}

func (f *editor) restore(src, dst *[]editState) {
	if n := len(*src); n > 0 {
		*dst = append(*dst, f.editState)
		f.editState = (*src)[n-1]
		*src = (*src)[:n-1]
	}
}

func (f *editor) edit(e *tcell.EventKey, paste bool) {
	lo, hi := f.selection()
	shift := e.Modifiers()&tcell.ModShift != 0
	ctrl := e.Modifiers()&tcell.ModCtrl != 0
	switch e.Key() {
	case tcell.KeyCtrlA:
		f.anchor, f.pos, f.selecting = 0, len(f.text), true
	case tcell.KeyCtrlZ:
		f.restore(&f.undo, &f.redo)
	case tcell.KeyCtrlY:
		f.restore(&f.redo, &f.undo)
	case tcell.KeyLeft:
		to := max(0, f.pos-1)
		if lo != hi && !shift {
			to = lo
		} else if ctrl {
			for to > 0 && unicode.IsSpace(f.text[to]) {
				to--
			}
			for to > 0 && !unicode.IsSpace(f.text[to-1]) {
				to--
			}
		}
		f.move(to, shift)
	case tcell.KeyRight:
		to := min(len(f.text), f.pos+1)
		if lo != hi && !shift {
			to = hi
		} else if ctrl {
			for to < len(f.text) && !unicode.IsSpace(f.text[to]) {
				to++
			}
			for to < len(f.text) && unicode.IsSpace(f.text[to]) {
				to++
			}
		}
		f.move(to, shift)
	case tcell.KeyHome:
		f.move(0, shift)
	case tcell.KeyEnd, tcell.KeyCtrlE:
		f.move(len(f.text), shift)
	case tcell.KeyDelete:
		if lo == hi {
			hi = min(len(f.text), hi+1)
		}
		f.replace(lo, hi, nil)
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if lo == hi {
			lo = max(0, lo-1)
		}
		f.replace(lo, hi, nil)
	case tcell.KeyRune, tcell.KeyEnter, tcell.KeyTab:
		r := e.Rune()
		if paste && e.Key() != tcell.KeyRune {
			r = ' '
		}
		if unicode.IsPrint(r) {
			f.insert([]rune{r})
		}
	}
}

// Render by terminal cell width, using rune offsets for selection boundaries.
func (a *app) paintText(f *editor, x, y, start, end int) {
	lo, hi := f.selection()
	left, right := max(start, min(end, lo)), max(start, min(end, hi))
	part := func(from, to int, fg, bg tcell.Color) {
		if to <= from {
			return
		}
		s := string(f.text[from:to])
		width := rw.StringWidth(s)
		a.put(x, y, width, s, fg, bg, false)
		x += width
	}
	part(start, left, white, panel)
	part(left, right, ground, mint)
	part(right, end, white, panel)
}
