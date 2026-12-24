package tui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

func tokens(n int64) string {
	if n < 10000 {
		return strconv.FormatInt(n, 10)
	}
	scale := float64(n)
	for _, unit := range []string{"K", "M", "B", "T"} {
		scale /= 1000
		if scale < 999.95 {
			return strings.TrimSuffix(fmt.Sprintf("%.1f", scale), ".0") + unit
		}
	}
	return fmt.Sprintf("%.1fT", scale)
}

func (s session) contextText() string {
	if s.Window == 0 {
		return "—"
	}
	used := "—"
	if s.Context > 0 {
		used = tokens(s.Context)
	}
	return used + "/" + tokens(int64(s.Window))
}

func (s session) modelName() string {
	if s.Model == "" {
		return "未配置"
	}
	return s.Model
}

// Short terminals reserve a single status line under the message editor.
func (a *app) compactTokens(t topic, s session, x, w int) {
	fields := []string{}
	if a.selected > 0 {
		fields = append(fields, "本题 "+tokens(t.Tokens))
	}
	if a.member >= 0 {
		fields = append(fields, "会话 "+tokens(s.Total), "上下文 "+s.contextText())
	} else {
		live, queued, _ := counts(t)
		fields = append(fields, fmt.Sprintf("运行 %d  排队 %d", live, queued))
	}
	status := strings.Join(fields, "  ")
	if rw.StringWidth(status) > w {
		status = strings.ReplaceAll(status, "  ", " ")
	}
	a.put(x, a.h-2, w, status, mint, ground, false)
}

func (a *app) sidebarTokens(t topic, s session, x int) int {
	y := a.h - 2
	metric := func(name, value string) {
		y--
		n := rw.StringWidth(value)
		a.put(x+2, y, 21-n, name, dim, panel, false)
		a.put(x+24-n, y, n, value, mint, panel, true)
		a.hits = append(a.hits, hit{x, y, 25, 1, a.openTokens})
	}
	if a.member >= 0 {
		metric("上下文", s.contextText())
		metric("会话 Token", tokens(s.Total))
		y--
		a.modelLink(s, x+2, y, 22, panel)
	}
	if a.selected > 0 {
		metric("本题 Token", tokens(t.Tokens))
	}
	return y
}

func (a *app) modelLink(s session, x, y, w int, bg tcell.Color) {
	label := s.modelName()
	if rw.StringWidth(label) > w-2 {
		label = "…" + rw.TruncateLeft(label, rw.StringWidth(label)-w+3, "")
	}
	a.put(x, y, w, "› "+label, white, bg, true)
	a.hits = append(a.hits, hit{x, y, w, 1, func() { a.openModels(s) }})
}
