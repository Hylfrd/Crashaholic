package tui

import (
	"fmt"
	"io"
	"strings"

	"github.com/Autumn-27/artex/internal/service"
)

var homeActions = [...][2]string{{"M", "新建手动项目"}, {"A", "新建自动项目"}, {"S", "设置"}, {"T", "工具管理"}, {"X", "停止后台…"}}

const projectOffset = len(homeActions)
const homeStop = projectOffset - 1

func (a *app) home() {
	if a.prefs.manager {
		a.toolManager()
		return
	}
	if a.settings {
		a.configView()
		return
	}
	width := min(a.w-6, 86)
	x := (a.w - width) / 2
	y := max(1, (a.h-15)/2)
	center := a.w / 2
	a.rule(center-21, y, 7)
	a.put(center-10, y, 10, "C R A S H", white, ground, true)
	a.put(center, y, 11, "A H O L I C", mint, ground, true)
	a.rule(center+15, y, 7)
	if a.disconnected {
		a.put(x, y+1, width, "后台未连接 · R 刷新状态 · 重新打开应用可启动后台", gold, ground, false)
	}
	y += 3
	col := width * 40 / 100
	right := x + col + 4
	rw := width - col - 4
	a.put(x, y, col, "开始", white, ground, true)
	a.put(right, y, rw, fmt.Sprintf("已有项目   %02d", len(a.projects)), white, ground, true)
	a.rule(x, y+1, col)
	a.rule(right, y+1, rw)
	y += 3
	row := func(i, left, top, w int, key, name, mode string) {
		bg, fg := ground, text
		if a.menu == i {
			bg, fg = active, white
			a.fill(left, top, w, 1, bg)
			a.put(left, top, 1, "▌", mint, bg, true)
		}
		a.put(left+2, top, 3, key, mint, bg, true)
		size := w - 7
		if mode != "" {
			size -= 5
			a.put(left+w-5, top, 5, mode, text, bg, false)
		}
		a.put(left+6, top, size, name, fg, bg, true)
		a.hits = append(a.hits, hit{left, top, w, 1, func() { a.menuAction(i) }})
	}
	for i, opt := range homeActions {
		row(i, x, y+2*i, col, opt[0], opt[1], "")
	}
	slots := (a.h - y) / 2
	from := max(0, a.menu-projectOffset+1-slots)
	if len(a.projects) == 0 {
		a.put(right+2, y, rw-2, "暂无项目", dim, ground, false)
	}
	for i := from; i < min(len(a.projects), from+slots); i++ {
		p := a.projects[i]
		top := y + 2*(i-from)
		mode := "手动"
		if p.Mode == "auto" {
			mode = "自动"
		}
		const statusWidth, deleteWidth = 7, 6
		statusX := right + rw - statusWidth - deleteWidth
		row(i+projectOffset, right, top, statusX-right, fmt.Sprintf("%02d", i+1), p.Name, mode)
		color := dim
		switch p.State() {
		case "运行中":
			color = green
		case "已暂停":
			color = gold
		case "不可用":
			color = red
		case "待开始":
			color = mint
		}
		a.put(statusX, top, statusWidth, p.State(), color, ground, true)
		a.hits = append(a.hits, hit{statusX, top, statusWidth, 1, func() { a.menuAction(i + projectOffset) }})
		a.put(right+rw-5, top, 4, "删除", red, ground, false)
		a.hits = append(a.hits, hit{right + rw - deleteWidth, top, deleteWidth, 1, func() { a.askHomeDelete(i) }})
	}
	a.footer("↑↓ 选择  Enter 打开  P 启停  Del 删除  R 刷新  Q 仅退出界面  X 停止后台", text)
}

func (a *app) cancelStop() {
	a.confirmStop = false
	a.hits = nil
}

func (a *app) stopBackend() {
	if !a.confirmStop || a.stopping != nil {
		return
	}
	a.hits = nil
	done := make(chan error, 1)
	a.stopping = done
	ctx, root := a.ctx, a.cfg.Root
	go func() { done <- service.Manage(ctx, root, "stop", io.Discard) }()
}

func (a *app) stopDialog() {
	a.hits = nil
	w := min(66, a.w-6)
	x, y := (a.w-w)/2, (a.h-12)/2
	a.fill(x, y, w, 12, panel)
	a.put(x, y, w, strings.Repeat("━", w), gold, panel, false)
	a.put(x+3, y+2, w-6, "停止后台并退出？", white, panel, true)
	a.put(x+3, y+4, w-6, "全部项目将停止，正在执行的任务会中断。", gold, panel, false)
	a.put(x+3, y+5, w-6, "保留项目和历史记录，连接此后台的其他终端将断开。", text, panel, false)
	if a.stopping != nil {
		a.put(x+3, y+9, w-6, activityIcon()+" 正在等待后台停止…", mint, panel, true)
		a.footer("停止后将退出当前界面", text)
		return
	}
	a.put(x+3, y+7, w-6, "只想退出当前界面？按 Q，后台继续运行。", text, panel, false)
	a.put(x+3, y+9, 18, " Enter 取消 ", white, active, true)
	a.put(x+w-19, y+9, 16, " Y 停止后台 ", white, red, true)
	a.hits = []hit{{x + 3, y + 9, 12, 1, a.cancelStop}, {x + w - 19, y + 9, 12, 1, a.stopBackend}}
	a.footer("Enter / Esc 取消    Y 停止全部项目并退出    Q 仅退出界面", text)
}

func (a *app) askHomeDelete(i int) {
	if i < 0 || i >= len(a.projects) || a.pasted {
		return
	}
	a.menu = projectOffset + i
	p := a.projects[i]
	if !p.Options.Paused {
		a.note = "请先按 P 暂停此项目，再删除"
		return
	}
	if p.Running > 0 {
		a.note = "项目仍有运行中的会话，请等待结束后再删除"
		return
	}
	// Confirm a stable project ID, never a row number.
	a.pendingDelete = &p.Info
	a.note = ""
	a.hits = nil
}

func (a *app) askDelete() {
	if a.backend == nil || a.panelOptions == nil {
		return
	}
	if !a.board.Paused {
		a.note = "请先退出设置，按 P 暂停此项目"
		return
	}
	for _, p := range a.projects {
		if p.ID == a.backend.id {
			selected := p.Info
			a.pendingDelete = &selected
			a.note = ""
			a.hits = nil
			return
		}
	}
}

func (a *app) finishDelete(confirm bool) {
	selected := a.pendingDelete
	a.pendingDelete = nil
	a.hits = nil
	if !confirm || selected == nil {
		return
	}
	err := a.client().Call(service.Request{Action: "delete", Project: selected.ID}, nil)
	switch {
	case err != nil:
		a.note = err.Error()
	default:
		a.note = "已删除项目 " + selected.Name
		a.panelOptions = nil
		a.close()
	}
	a.list()
	if err == nil && len(a.projects) == 0 {
		a.menu = 0
	}
}

func (a *app) deleteDialog() {
	a.hits = nil
	w := min(66, a.w-6)
	x, y := (a.w-w)/2, (a.h-11)/2
	a.fill(x, y, w, 11, panel)
	a.put(x, y, w, strings.Repeat("━", w), red, panel, false)
	a.put(x+3, y+2, w-6, "永久删除项目？", red, panel, true)
	a.put(x+3, y+4, w-6, a.pendingDelete.Name, white, panel, true)
	a.put(x+3, y+6, w-6, "将清除全部会话、题目原件、工作区、报告与数据库。", text, panel, false)
	a.put(x+3, y+8, 14, " Enter 取消 ", white, active, true)
	a.put(x+w-18, y+8, 15, " Y 永久删除 ", white, red, true)
	a.hits = []hit{{x + 3, y + 8, 14, 1, func() { a.finishDelete(false) }}, {x + w - 18, y + 8, 15, 1, func() { a.finishDelete(true) }}}
	a.footer("Y 永久删除   Enter / Esc 取消   保留全局配置", gold)
}

func (a *app) dialog() {
	w := min(62, a.w-6)
	x, y := (a.w-w)/2, (a.h-12)/2
	a.fill(x, y, w, 12, panel)
	a.put(x, y, w, strings.Repeat("━", w), brand, panel, false)
	a.put(x+3, y+2, w-6, "创建"+modeName(a.form), white, panel, true)
	hint := "给 Main 发消息即启动。按 P 暂停或恢复。"
	if a.form == "auto" {
		hint = "创建后设置比赛 MCP 与赛程，按 P 启用。"
	}
	a.put(x+3, y+4, w-6, hint, text, panel, false)
	a.put(x+3, y+6, w-6, "项目名称", mint, panel, true)
	a.put(x+3, y+7, 2, "›", mint, panel, true)
	a.input(x+5, y+7, w-8)
	a.put(x+3, y+8, w-6, strings.Repeat("─", w-6), edge, panel, false)
	a.put(x+3, y+10, w-6, "Enter 创建并打开    Esc 取消", text, panel, false)
}
