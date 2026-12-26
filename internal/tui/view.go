package tui

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

var (
	brand  = tcell.NewHexColor(0x2F80FF)
	ground = tcell.NewHexColor(0x08111F)
	panel  = tcell.NewHexColor(0x101D30)
	active = tcell.NewHexColor(0x193656)
	white  = tcell.NewHexColor(0xD5EFFF)
	text   = tcell.NewHexColor(0xB4C4D5)
	dim    = tcell.NewHexColor(0x8296AC)
	edge   = tcell.NewHexColor(0x304257)
	mint   = tcell.NewHexColor(0x64C8FF)
	gold   = tcell.NewHexColor(0xF6C470)
	blue   = tcell.NewHexColor(0x70A7FF)
	green  = tcell.NewHexColor(0x93E6A0)
	red    = tcell.NewHexColor(0xFF9095)
)

func (a *app) put(x, y, w int, s string, fg, bg tcell.Color, bold bool) {
	if w <= 0 {
		return
	}
	st := tcell.StyleDefault.Foreground(fg).Background(bg).Bold(bold)
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	for _, r := range rw.Truncate(s, w, "…") {
		n := rw.RuneWidth(r)
		if n < 1 {
			continue
		}
		a.screen.SetContent(x, y, r, nil, st)
		x += n
	}
}
func (a *app) fill(x, y, w, h int, c tcell.Color) {
	for dy := range h {
		// Blank input cells must also have a visible foreground: the terminal
		// draws IME composition into them before we receive committed runes.
		a.put(x, y+dy, w, strings.Repeat(" ", w), white, c, false)
	}
}
func (a *app) rule(x, y, w int) {
	a.put(x, y, w, strings.Repeat("─", w), edge, ground, false)
}
func (a *app) draw() {
	a.w, a.h = a.screen.Size()
	a.hits = nil
	a.screen.HideCursor()
	// Set cells without invalidating the terminal's previous frame.
	a.fill(0, 0, a.w, a.h, ground)
	defer a.screen.Show()
	if a.w < 72 || a.h < 20 {
		a.put(0, 0, a.w, "请放大终端至 72 × 20 以上", gold, ground, true)
		return
	}
	if a.backend == nil {
		a.home()
	} else {
		a.dashboard()
	}
	if a.form != "" && a.form != "chat" {
		a.dialog()
	}
	if a.panelOptions != nil {
		a.drawProjectPanel()
		return
	}
	if a.modelMenu != nil {
		a.drawModels()
	}
	if a.tokenMenu != nil {
		a.drawTokens()
	}
	if a.pendingDelete != nil {
		a.deleteDialog()
		return
	}
	if a.confirmStop {
		a.stopDialog()
		return
	}
	if a.note != "" {
		a.footer(a.note, gold)
	}
}

func (a *app) footer(msg string, color tcell.Color) {
	a.fill(0, a.h-1, a.w, 1, panel)
	a.put(2, a.h-1, a.w-3, msg, color, panel, false)
}

func (a *app) top(name, badge string) {
	a.fill(0, 0, a.w, 1, panel)
	a.put(2, 0, 5, "CRASH", white, panel, true)
	a.put(7, 0, 6, "AHOLIC", mint, panel, true)
	a.put(15, 0, 1, "╱", blue, panel, true)
	a.put(18, 0, a.w-rw.StringWidth(badge)-22, name, white, panel, true)
	a.put(a.w-rw.StringWidth(badge)-2, 0, rw.StringWidth(badge), badge, mint, panel, true)
}
func modeName(mode string) string {
	if mode == "auto" {
		return "自动比赛"
	}
	return "手动项目"
}
func (a *app) side() int { return min(34, max(25, a.w/4)) }
func state(s string) (string, tcell.Color) {
	switch s {
	case "running":
		return "运行中", mint
	case "completed":
		return "本轮完成", dim
	case "queued":
		return "队列中", gold
	case "delivered":
		return "已送达", blue
	case "failed":
		return "失败", red
	case "blocked":
		return "受阻", gold
	case "waiting_environment":
		return "等待环境", gold
	case "waiting_user_environment":
		return "等待用户容器", gold
	case "environment_starting":
		return "启动环境", gold
	case "waiting_user":
		return "等待用户回答", gold
	case "material_pending":
		return "获取材料中", gold
	case "waiting":
		return "等回报", dim
	case "unpublished":
		return "未发布", gold
	case "stalled":
		return "已停滞", gold
	case "budget_exhausted":
		return "达到上限", gold
	case "paused":
		return "已暂停", gold
	case "outside_window":
		return "等待赛程", dim
	case "wp_disabled":
		return "报告关闭", dim
	case "waiting_verdict":
		return "等回执", gold
	case "complete":
		return "已通过", green
	case "interrupted":
		return "已中断", gold
	case "timed_out":
		return "已超时", gold
	case "cancelled":
		return "已停止", dim
	case "idle", "":
		return "待命", dim
	}
	return s, dim
}
func memberName(t topic, j int) string {
	if j < 0 {
		return "题目概览"
	}
	if j >= len(t.Sessions) {
		return ""
	}
	role := t.Sessions[j].Role
	if role != "solver" {
		return displayRole(role)
	}
	n := 0
	for _, s := range t.Sessions[:j+1] {
		if s.Role == role {
			n++
		}
	}
	return fmt.Sprintf("Solver %d", n)
}
func (a *app) messages(t topic, s session, x, w int) {
	rows := a.historyRows.render(a.lines, w, a.expandTools, a.toolFold)
	divider := a.h - 4
	if a.form == "chat" {
		divider = a.drawDraft(x, w, memberName(t, a.member))
	}
	end := divider
	if !a.disconnected && a.form != "chat" && (a.progress.id != 0 || a.progress.queued > 0) {
		end--
		a.activity(x, end, w, s)
		if a.progress.text != "" {
			// Live text is transient and may contain incomplete Markdown. Render
			// it literally until the final reply replaces it in history.
			rows = append(rows, mdRow{{displayRole(s.Role), mdBody.Foreground(mint).Bold(true), historyAction{}}})
			rows = append(rows, wrapSpans(mdRow{{a.progress.text, mdBody, historyAction{}}}, w)...)
		}
	}
	visible := max(0, end-6)
	if anchor := a.revealFold; anchor.key != 0 {
		// Keep the clicked header in view after expanding its content.
		for _, n := range a.historyRows.nodes {
			if n.key == anchor.key && n.message == anchor.message {
				a.scroll = max(0, len(rows)-visible-max(0, n.row-1))
				break
			}
		}
		a.revealFold = foldNode{}
	}
	a.scroll = min(a.scroll, max(0, len(rows)-visible))
	start := max(0, len(rows)-visible-a.scroll)
	for i, r := range rows[start:min(start+visible, len(rows))] {
		y := 6 + i
		r.draw(a.screen, x, y)
		if a.form != "chat" {
			col := 0
			for _, part := range r {
				width := rw.StringWidth(part.value)
				if part.action.Kind != "" && width > 0 {
					action := part.action
					a.hits = append(a.hits, hit{x + col, y, width, 1, func() { a.runAction(action) }})
				}
				col += width
			}
		}
	}
	if a.form != "chat" {
		for _, n := range a.historyRows.nodes {
			if n.row < start || n.row >= start+visible {
				continue
			}
			y := 6 + n.row - start
			a.hits = append(a.hits, hit{x, y, w, 1, func() { a.toggleFold(n) }})
		}
	}
	a.rule(x, divider, w)
	if a.form != "chat" && s.ID != "" {
		if a.scroll > 0 {
			a.put(x, divider, w, fmt.Sprintf(" ↑ %d 行 ", a.scroll), gold, ground, false)
		}
		a.fill(x, divider+1, w, 1, panel)
		a.put(x+1, divider+1, w-2, "›  给 "+memberName(t, a.member)+" 发消息", text, panel, false)
		a.hits = append(a.hits, hit{x, divider + 1, w, 1, func() { a.begin("chat") }})
	}
}
func (a *app) input(x, y, w int) {
	f := a.draft
	first := f.pos
	offset := 0
	for first > 0 {
		n := rw.RuneWidth(f.text[first-1])
		if offset+n >= w-1 {
			break
		}
		offset += n
		first--
	}
	a.screen.ShowCursor(x+offset, y)
	end := f.pos
	for end < len(f.text) && offset+rw.RuneWidth(f.text[end]) < w {
		offset += rw.RuneWidth(f.text[end])
		end++
	}
	a.paintText(&f, x, y, first, end)
}
