package tui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

type tokenDialog struct{ x, y, w, h int }

func (a *app) openTokens() {
	if a.form != "" || a.modelMenu != nil {
		return
	}
	a.tokenMenu = &tokenDialog{}
	a.note = ""
}

func (a *app) tokenKey(e *tcell.EventKey) {
	if a.pasted || a.tokenMenu == nil {
		return
	}
	switch e.Key() {
	case tcell.KeyEscape, tcell.KeyEnter:
		a.tokenMenu = nil
	case tcell.KeyRune:
		if e.Rune() == 'k' || e.Rune() == 'K' {
			a.tokenMenu = nil
		}
	case tcell.KeyCtrlC:
		a.quit = true
	}
}

func commaInt(n int64) string {
	raw := strconv.FormatInt(n, 10)
	if len(raw) <= 3 {
		return raw
	}
	first := len(raw) % 3
	if first == 0 {
		first = 3
	}
	var b strings.Builder
	b.WriteString(raw[:first])
	for i := first; i < len(raw); i += 3 {
		b.WriteByte(',')
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}

func ratioText(part, total int64) string {
	if total <= 0 {
		return "—"
	}
	if part < 0 {
		part = 0
	}
	if part > total {
		part = total
	}
	return fmt.Sprintf("%.1f%%", float64(part)/float64(total)*100)
}

func (a *app) drawTokens() {
	if a.tokenMenu == nil {
		return
	}
	u := a.board.Summary
	detailed := u.Input+u.Output > 0
	var roles []runtime.RoleUsage
	for _, role := range u.Roles {
		if role.Total > 0 || role.Requests > 0 {
			roles = append(roles, role)
		}
	}

	// The supported terminal starts at 72×20. A single role would just
	// repeat the project totals, so only show the breakdown for teams.
	w := min(76, a.w-4)
	h := 6
	if detailed {
		h += 3
	}
	if u.Tools.Calls > 0 {
		h += 2
	}
	if len(roles) > 1 {
		roles = roles[:min(len(roles), a.h-h-3)]
		h += 2 + len(roles)
	}
	tight := h > a.h-2
	if tight {
		h--
	}
	x, y := (a.w-w)/2, (a.h-h)/2
	a.tokenMenu.x, a.tokenMenu.y, a.tokenMenu.w, a.tokenMenu.h = x, y, w, h
	a.hits = nil
	a.footer("", text)
	a.fill(x, y, w, h, panel)
	left, width := x+3, w-6
	row := y + 1
	right := func(end, size int, value string, color tcell.Color) {
		if rw.StringWidth(value) > size {
			value = rw.Truncate(value, size, "…")
		}
		n := rw.StringWidth(value)
		a.put(left+end-n, row, n, value, color, panel, false)
	}
	rule := func() {
		a.put(left, row, width, strings.Repeat("─", width), edge, panel, false)
		row++
	}
	a.put(left, row, 10, "项目用量", white, panel, true)
	right(width, width-12, a.board.Name, dim)
	row++
	rule()

	if u.Total == 0 && u.Requests == 0 {
		row++
		a.put(left, row, width, "暂无 Token 用量", dim, panel, false)
		row++
	} else {
		metric := func(col int, label, value string, color tcell.Color) {
			step := (width + 2) / 3
			start := left + col*step
			size := step - 2
			a.put(start, row, size, label, dim, panel, false)
			a.put(start, row+1, size, value, color, panel, true)
		}
		metric(0, "总 Token", commaInt(u.Total), mint)
		if u.Requests > 0 {
			metric(1, "模型请求", commaInt(u.Requests), white)
		} else if u.Sessions > 0 {
			metric(1, "会话", commaInt(u.Sessions), white)
		}
		if u.Input > 0 {
			metric(2, "缓存命中率", ratioText(u.CacheRead, u.Input), mint)
		}
		row += 2
		if detailed {
			if !tight {
				row++
			}
			metric(0, "输入", commaInt(u.Input), white)
			metric(1, "输出", commaInt(u.Output), white)
			metric(2, "缓存未命中", commaInt(max(int64(0), u.Input-u.CacheRead)), white)
			row += 2
		}
	}
	if len(roles) > 1 {
		rule()
		tableRow := func(name, sessions, requests, total, share, hit string, color tcell.Color) {
			a.put(left, row, 9, name, color, panel, false)
			right(width*28/100, 7, sessions, color)
			right(width*45/100, 9, requests, color)
			right(width*65/100, 10, total, color)
			right(width*81/100, 8, share, color)
			right(width, 10, hit, color)
			row++
		}
		tableRow("角色", "会话", "请求", "Token", "占比", "命中率", dim)
		for _, r := range roles {
			req := commaInt(r.Requests)
			if r.Requests == 0 && r.Total > r.Input+r.Output {
				req = "—"
			}
			tableRow(displayRole(r.Role), commaInt(r.Sessions), req, tokens(r.Total),
				ratioText(r.Total, u.Total), ratioText(r.CacheRead, r.Input), text)
		}
	}
	if tools := u.Tools; tools.Calls > 0 {
		rule()
		a.put(left, row, width, "工具调用  "+commaInt(tools.Calls), text, panel, false)
		parts := []string{}
		for _, item := range []struct {
			name string
			n    int64
		}{{"失败", tools.Failed}, {"中断", tools.Interrupted}, {"运行中", tools.Running}} {
			if item.n > 0 {
				parts = append(parts, item.name+" "+commaInt(item.n))
			}
		}
		right(width, width-20, strings.Join(parts, "   "), dim)
	}
}
