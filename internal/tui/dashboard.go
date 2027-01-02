package tui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

// Keep a category's position stable as new challenges arrive.
func grouped(b board) board {
	if len(b.Topics) < 2 {
		return b
	}
	labels := map[string]string{}
	groups := map[string][]topic{}
	var order []string
	for _, t := range b.Topics[1:] {
		name := strings.TrimSpace(t.Category)
		if name == "" {
			name = "未分类"
		}
		key := strings.ToLower(name)
		if _, ok := labels[key]; !ok {
			order = append(order, key)
			labels[key] = name
		}
		t.Category = labels[key]
		groups[key] = append(groups[key], t)
	}
	b.Topics = []topic{b.Topics[0]}
	for _, key := range order {
		b.Topics = append(b.Topics, groups[key]...)
	}
	return b
}

func flagState(t topic) (string, tcell.Color) {
	if t.FlagProgress != nil {
		if t.FlagProgress.IsCompleted || t.FlagProgress.FlagCount > 0 && t.FlagProgress.CorrectFlagCount >= t.FlagProgress.FlagCount {
			return "已全部通过", green
		}
		if t.FlagProgress.FlagCount > 0 {
			return fmt.Sprintf("已通过 %d/%d", t.FlagProgress.CorrectFlagCount, t.FlagProgress.FlagCount), mint
		}
		if t.FlagProgress.CorrectFlagCount > 0 {
			return fmt.Sprintf("已通过 %d", t.FlagProgress.CorrectFlagCount), mint
		}
		return "进行中", dim
	}
	if t.AcceptedFlags > 1 {
		if t.TaskState == "complete" {
			return "已全部通过", green
		}
		return fmt.Sprintf("已通过 %d", t.AcceptedFlags), mint
	}
	switch t.FlagStatus {
	case "DELIVERED":
		if t.Unlinked {
			return "未提交 · 未关联", gold
		}
		return "未提交", gold
	case "ACCEPTED":
		return "已通过", green
	case "SUBMITTING":
		return "提交中", mint
	case "FOUND":
		return "已发现", mint
	case "REJECTED":
		return "未通过", red
	case "RETRYABLE":
		return "等待环境后重试", gold
	case "UNKNOWN":
		if t.Reviewable {
			return "待 Main 复核", gold
		}
		return "回执未知", gold
	}
	return "等待中", dim
}

func hintLabel(t topic) string {
	if t.HintsUsed <= 0 {
		return ""
	}
	if t.HintLimit > 0 {
		return fmt.Sprintf("提示 %d/%d", t.HintsUsed, t.HintLimit)
	}
	return fmt.Sprintf("提示 %d", t.HintsUsed)
}
func reportState(t topic) (string, tcell.Color) {
	if t.NoReport {
		return "未启用", dim
	}
	switch t.Writeup {
	case "invalidated":
		return "已失效", dim
	case "delivered":
		return "已交付", green
	case "running":
		return "撰写中", gold
	case "completed":
		return "待发布", gold
	case "", "not_started":
		return "未开始", dim
	}
	return state(t.Writeup)
}

type statusSpan struct {
	text  string
	color tcell.Color
}

func stage(t topic) []statusSpan {
	var parts []statusSpan
	if t.FlagProgress != nil || t.AcceptedFlags > 0 || t.FlagStatus == "ACCEPTED" {
		label, color := flagState(t)
		parts = append(parts, statusSpan{text: "Flag " + label, color: color})
		if hint := hintLabel(t); hint != "" {
			parts = append(parts, statusSpan{text: "  " + hint, color: mint})
		}
	} else if hint := hintLabel(t); hint != "" {
		parts = append(parts, statusSpan{text: hint, color: mint})
	}
	switch t.TaskState {
	case "complete", "waiting_verdict":
		if len(parts) == 0 {
			f, c := flagState(t)
			parts = append(parts, statusSpan{text: "Flag " + f, color: c})
		}
		if !t.NoReport && t.Writeup != "" && t.Writeup != "not_started" {
			wp, c := reportState(t)
			parts = append(parts, statusSpan{text: "   WP " + wp, color: c})
		}
		return parts
	case "running", "idle", "":
	default:
		label, c := state(t.TaskState)
		if len(parts) == 0 {
			return []statusSpan{{text: label, color: c}}
		}
		return append(parts, statusSpan{text: "   " + label, color: c})
	}
	running, solvers := "", 0
	for _, s := range t.Sessions {
		if s.State == "running" {
			running = s.Role
			if running == "solver" {
				solvers++
			}
		}
	}
	if solvers > 0 {
		run := statusSpan{text: fmt.Sprintf("Solver × %d  运行中", solvers), color: mint}
		if len(parts) > 0 {
			run.text = "   " + run.text
			return append(parts, run)
		}
		return []statusSpan{run}
	}
	if running != "" {
		run := statusSpan{text: displayRole(running) + " 处理中", color: blue}
		if len(parts) > 0 {
			run.text = "   " + run.text
			return append(parts, run)
		}
		return []statusSpan{run}
	}
	if len(t.Sessions) == 0 {
		if len(parts) > 0 {
			return parts
		}
		return []statusSpan{{text: "等待分配", color: dim}}
	}
	label, c := state(t.TaskState)
	if len(parts) > 0 {
		return append(parts, statusSpan{text: "   " + label, color: c})
	}
	return []statusSpan{{text: label, color: c}}
}
func focus(t topic) int {
	for _, status := range []string{"running", "queued", "paused", "environment_starting", "waiting_environment", "waiting_user_environment", "waiting_user", "blocked", "failed"} {
		for i, s := range t.Sessions {
			if s.State == status {
				return i
			}
		}
	}
	return len(t.Sessions) - 1
}

func (a *app) navigation() {
	w := a.side()
	a.fill(0, 1, w, a.h-2, panel)
	bg := panel
	if a.selected == 0 {
		bg = active
		a.fill(1, 2, w-2, 1, bg)
	}
	a.put(3, 2, w-5, "Main", white, bg, true)
	a.hits = append(a.hits, hit{0, 2, w, 1, func() { a.choose(0, 0) }})
	topics := a.board.Topics
	if len(topics) <= 1 {
		a.put(3, 5, w-5, "等待接收题目", dim, panel, false)
		return
	}
	// Leave the first visible category on screen when the list scrolls.
	start, used := 1, 0
	const step = 3
	for i := a.selected; i > 0; i-- {
		used += step
		if i == a.selected || topics[i].Category != topics[i+1].Category {
			used++
		}
		if used > a.h-4 {
			start = i + 1
			break
		}
	}
	y := 4
	for i := start; i < len(topics); i++ {
		t := topics[i]
		if i == start || t.Category != topics[i-1].Category {
			if y+3 > a.h-1 {
				break
			}
			a.put(2, y, w-4, "── "+t.Category+" "+strings.Repeat("─", max(0, w-8-rw.StringWidth(t.Category))), dim, panel, true)
			y++
		}
		if y+2 > a.h-1 {
			break
		}
		bg, fg := panel, text
		if i == a.selected {
			bg, fg = active, white
			a.fill(0, y, w, 2, bg)
			a.put(0, y, 1, "▌", mint, bg, true)
			a.put(0, y+1, 1, "▌", mint, bg, true)
		}
		a.put(2, y, w-3, fmt.Sprintf("%02d  %s", i, t.Name), fg, bg, true)
		parts := stage(t)
		width := 0
		for _, part := range parts {
			width += rw.StringWidth(part.text)
		}
		if width > w-4 && len(parts) > 1 {
			parts[1].text = " " + strings.TrimLeft(parts[1].text, " ")
		}
		x := 3
		for _, part := range parts {
			a.put(x, y+1, w-x, part.text, part.color, bg, false)
			x += rw.StringWidth(part.text)
		}
		a.hits = append(a.hits, hit{0, y, w, 2, func() { a.choose(i, -1) }})
		y += step
	}
}

func (a *app) dashboard() {
	b := a.board
	accepted, local, reports, knownTotal := 0, 0, 0, 0
	hasProgress, allKnown, multiFlag := false, true, false
	topics := b.Topics
	if len(topics) > 0 {
		topics = topics[1:]
	}
	for _, t := range topics {
		count := t.AcceptedFlags
		if count == 0 && t.FlagStatus == "ACCEPTED" {
			count = 1
		}
		accepted += count
		if count > 1 {
			multiFlag = true
		}
		pending := t.LocalPending
		if pending == 0 && t.FlagStatus == "DELIVERED" {
			pending = 1
		}
		local += pending
		if t.Writeup == "delivered" {
			reports++
		}
		if t.FlagProgress != nil && t.FlagProgress.FlagCount > 0 {
			hasProgress = true
			knownTotal += t.FlagProgress.FlagCount
		} else {
			allKnown = false
			if t.FlagProgress != nil {
				hasProgress = true
			}
		}
	}
	badge := ""
	if hasProgress || multiFlag {
		if allKnown && knownTotal > 0 {
			badge = fmt.Sprintf("Flag %d/%d", accepted, knownTotal)
		} else {
			badge = fmt.Sprintf("已通过 %d 枚", accepted)
		}
	} else {
		badge = fmt.Sprintf("通过 %d/%d", accepted, max(0, len(b.Topics)-1))
	}
	if local > 0 {
		badge += fmt.Sprintf("  未提交 %d", local)
	}
	badge += fmt.Sprintf("  WP %d  总 Token %s", reports, tokens(b.Summary.Total))
	if b.Phase != "" {
		badge = b.Phase + "  " + badge
	}
	if rw.StringWidth(badge) > a.w-27 {
		badge = strings.Replace(badge, "总 Token ", "Tk ", 1)
		badge = strings.ReplaceAll(badge, "  ", " ")
	}
	a.top(b.Name, badge)
	a.navigation()
	t, s := a.current()
	tokenX := a.w - rw.StringWidth(badge) - 2
	a.hits = append(a.hits, hit{tokenX, 0, rw.StringWidth(badge), 1, a.openTokens})
	x := a.side() + 2
	w := a.w - x - 2
	wide := a.w >= 110
	if wide {
		w -= 26
		a.team(t, s)
	}
	title := "Main"
	if a.selected != 0 {
		title = t.Name + "   /   " + t.Category
	}
	a.put(x, 2, w-13, title, white, ground, true)
	if a.selected > 0 && !wide {
		a.tabs(t, x, 3, w)
	}
	if a.member >= 0 {
		label, c := state(s.State)
		a.put(x+w-10, 2, 10, label, c, ground, true)
	}
	if !wide && a.selected > 0 {
		a.rule(x, 4, w)
	} else {
		a.rule(x, 3, w)
	}
	if a.member < 0 {
		a.roadmap(t, x, w)
	} else {
		a.messages(t, s, x, w)
	}
	if !wide {
		a.compactTokens(t, s, x, w)
		if s.ID != "" {
			a.modelLink(s, x, 5, w, ground)
		}
	}
	action, back, pause := "输入", "返回", "暂停"

	if a.member < 0 {
		action = "进入会话"
	} else if a.selected > 0 {
		back = "概览"
	}
	if b.Mode == "auto" {
		if b.active() {
			pause = "手动关闭赛程"
		} else {
			pause = "手动启动赛程"
		}
	} else if b.Options.Paused {
		pause = "继续"
	}
	hint := "↑↓ 题目   ←→ 会话   Enter " + action + "   P " + pause + "   Esc " + back
	if a.w >= 88 {
		hint += "   S 项目设置"
	} else {
		hint = "↑↓ 题目  ←→ 会话  Enter " + action + "  L 模型  S 设置  P " + pause + "  Esc " + back
	}
	if a.form == "chat" {
		hint = "Enter 发送   Ctrl+Enter 换行   Ctrl+G 粘贴   @ 文件   Esc 取消"
		if lo, hi := a.draft.selection(); lo != hi {
			hint = "Ctrl+C 复制   Ctrl+X 剪切   Ctrl+Z 撤销   Esc 取消选择"
		}
		if a.compose.path != nil {
			hint = "↑↓ 选择   Tab 补全   Enter 添加文件   Esc 返回"
		}
	}
	if a.sending != nil {
		a.screen.HideCursor()
		a.footer(activityIcon()+" 正在发送给 "+memberName(t, a.member)+"…", mint)
	} else if s.ID != "" && a.form == "" {
		a.sessionFooter(pause, back)
	} else {
		a.footer(hint, text)
	}
}

func (a *app) sessionFooter(pause, back string) {
	tools, messages := "T 展开工具", "H 展开消息"
	if a.historyRows.openGroups > 0 {
		tools = "T 收起工具"
	}
	if a.expandMessages {
		messages = "H 收起消息"
	}
	x := 2
	a.footer("", text)
	for _, item := range []struct {
		label  string
		action func()
	}{{tools, a.toggleTools}, {messages, a.toggleMessages}} {
		w := rw.StringWidth(item.label)
		a.put(x, a.h-1, w, item.label, mint, panel, true)
		if a.note == "" {
			a.hits = append(a.hits, hit{x, a.h - 1, w, 1, item.action})
		}
		x += w + 2
	}
	// Keep both controls visible even at the minimum 72-column width.
	room := a.w - x - 1
	hint := "Enter 输入  P " + pause + "  S 设置  Esc " + back
	full := "↑↓ 题目  ←→ 会话  Enter 输入  L 模型  K Token  P " + pause + "  S 项目设置  Esc " + back
	if rw.StringWidth(full) <= room {
		hint = full
	} else {
		if rw.StringWidth(hint) > room {
			hint = strings.ReplaceAll(hint, "  ", " ")
		}
		for _, extra := range []string{"  L 模型", "  K Token", "  ↑↓ 题目  ←→ 会话"} {
			if rw.StringWidth(hint+extra) <= room {
				hint += extra
			}
		}
	}
	a.put(x, a.h-1, room, hint, text, panel, false)
}

func (a *app) team(t topic, s session) {
	x := a.w - 26
	a.fill(x, 1, 26, a.h-2, panel)
	bottom := a.sidebarTokens(t, s, x)
	if a.selected == 0 {
		a.put(x+2, 2, 22, "项目状态", white, panel, true)
		a.projectSummary(x, bottom)
		total, running, waiting := 0, 0, 0
		for _, ch := range a.board.Topics {
			for _, s := range ch.Sessions {
				total++
				if s.State == "running" {
					running++
				}
				waiting += s.Pending
			}
		}
		for i, v := range []string{modeName(a.board.Mode), fmt.Sprintf("题目     %d", len(a.board.Topics)-1), fmt.Sprintf("会话     %d", total), fmt.Sprintf("运行中   %d", running), fmt.Sprintf("待处理   %d", waiting)} {
			a.put(x+2, 4+2*i, 22, v, text, panel, false)
		}
		a.modelSwitchSummary(x, bottom)
		return
	}
	row := func(i, y int) {
		bg, fg := panel, text
		if a.member == i {
			bg, fg = active, white
			a.fill(x+1, y, 24, 1, bg)
		}
		a.put(x+2, y, 14, memberName(t, i), fg, bg, true)
		if i >= 0 {
			status, c := state(t.Sessions[i].State)
			a.put(x+17, y, 8, status, c, bg, false)
		}
		a.hits = append(a.hits, hit{x, y, 26, 1, func() { a.choose(a.selected, i) }})
	}
	row(-1, 2)
	a.put(x+2, 4, 22, fmt.Sprintf("会话  /  %02d", len(t.Sessions)), dim, panel, true)
	stats := min(7, bottom-9)
	slots := max(1, (bottom-stats-5)/2)
	start := max(0, a.member-slots+1)
	for i := start; i < min(len(t.Sessions), start+slots); i++ {
		row(i, 6+2*(i-start))
	}
	live, queued, solvers := counts(t)
	activeSolvers := 0
	for _, s := range t.Sessions {
		if s.Role == "solver" && s.State == "running" {
			activeSolvers++
		}
	}
	solverLoad := fmt.Sprint(activeSolvers)
	if t.SolverLimit > 0 {
		solverLoad = fmt.Sprintf("%d / %d", activeSolvers, t.SolverLimit)
	}
	metrics := [][2]string{
		{"会话", fmt.Sprint(len(t.Sessions))},
		{"Solver 累计", fmt.Sprint(solvers)},
		{"Solver 并发", solverLoad},
		{"运行中", fmt.Sprint(live)},
		{"排队", fmt.Sprint(queued)},
		{"模型调用", fmt.Sprint(t.Calls)},
		{"材料版本", fmt.Sprintf("v%03d", t.Version)},
	}
	y := bottom - stats
	for i, m := range metrics[:stats] {
		a.put(x+2, y+i, 12, m[0], dim, panel, false)
		a.put(x+14, y+i, 10, fmt.Sprintf("%9s", m[1]), white, panel, false)
	}
}

func (a *app) modelSwitchSummary(x, bottom int) {
	if len(a.board.ModelSwitches) == 0 || bottom < 21 {
		return
	}
	a.put(x+2, 19, 22, "模型切换", gold, panel, true)
	for i, item := range a.board.ModelSwitches {
		y := 20 + i
		if y >= bottom {
			break
		}
		profile := item.Profile
		if slash := strings.LastIndex(profile, "/"); slash >= 0 {
			profile = profile[slash+1:]
		}
		a.put(x+2, y, 22, displayRole(item.Role)+" → "+profile, gold, panel, false)
	}
}

func (a *app) tabs(t topic, x, y, w int) {
	from := max(-1, a.member-w/12+1)
	for i := from; i < len(t.Sessions) && w >= 11; i++ {
		bg, fg := ground, dim
		if a.member == i {
			bg, fg = active, mint
		}
		a.fill(x, y, 11, 1, bg)
		a.put(x+1, y, 10, memberName(t, i), fg, bg, true)
		a.hits = append(a.hits, hit{x, y, 11, 1, func() { a.choose(a.selected, i) }})
		x += 12
		w -= 12
	}
}
