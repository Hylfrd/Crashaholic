package tui

import (
	"errors"
	"os/exec"
	"runtime"
	"strings"

	"github.com/Autumn-27/artex/internal/settings"
)

const (
	toolAll = iota
	toolPacks
	toolCLI
	toolSkills
	toolServers
	toolEnvironment
)

var toolTabs = []string{"全部", "工具包", "命令与库", "Skills", "工具 MCP", "环境"}

func (a *app) toolManager() {
	p := &a.prefs
	w := min(118, a.w-4)
	x := (a.w - w) / 2
	a.top("设置  /  工具管理", "Esc 返回设置")
	a.hits = append(a.hits, hit{a.w - 17, 0, 17, 1, func() { a.prefs = preferences{}; a.note = "" }})
	for i, label := range toolTabs {
		left, right := x+i*w/len(toolTabs), x+(i+1)*w/len(toolTabs)
		bg, fg := panel, text
		if p.category == i {
			bg, fg = active, mint
		}
		a.fill(left, 2, right-left-1, 1, bg)
		a.put(left+1, 2, right-left-2, label, fg, bg, true)
		a.hits = append(a.hits, hit{left, 2, right - left, 1, func() { a.toolTab(i) }})
	}
	if p.category == toolEnvironment {
		a.environmentView(x, 4, w)
	} else {
		a.toolView(x, 4, w)
	}
	if p.edit != nil {
		a.configDialog(x, w)
	}
}

func (a *app) toolTab(i int) {
	p := &a.prefs
	p.row = 0
	p.category = (i + len(toolTabs)) % len(toolTabs)
	p.tools = nil
	a.note = ""
}

func toolFields(c settings.Config) []preference {
	t := c.Tools
	shell := toggle("Linux Bash", "tools", !t.DisableShell, func(c *settings.Config, on bool) { c.Tools.DisableShell = !on })
	shell.hint = "控制 Triage、Command、Solver 的 Bash、后台任务和本地命令摘要"
	skills := toggle("Skills", "tools", !t.DisableSkills, func(c *settings.Config, on bool) { c.Tools.DisableSkills = !on })
	skills.hint = "让模型按需加载已授权的 Skill 正文"
	services := toggle("工具 MCP", "tools", !t.DisableMCP, func(c *settings.Config, on bool) { c.Tools.DisableMCP = !on })
	services.hint = "控制扩展服务连接。比赛平台通过设置中的比赛 MCP 独立管理"
	py := preference{label: "Python 解释器", section: "tools", value: t.Python, hint: "命令名或绝对路径。留空沿用工具包设置。单项指定的解释器优先", set: func(c *settings.Config, v string) error {
		if strings.ContainsAny(v, "\r\n\x00") {
			return errors.New("无效的解释器路径")
		}
		c.Tools.Python = v
		return nil
	}}
	if py.value == "" {
		py.display = "跟随工具包 · 默认 python3"
	}
	return []preference{shell, skills, services, py,
		integer("Bash 默认超时（秒）", "tools", t.ShellTimeout, 1, 86400, func(c *settings.Config, v int) { c.Tools.ShellTimeout = v }),
		integer("读取上限（字节）", "tools", int(t.ReadMax), 1, 16<<20, func(c *settings.Config, v int) { c.Tools.ReadMax = int64(v) }),
		integer("写入上限（字节）", "tools", int(t.WriteMax), 1, 16<<20, func(c *settings.Config, v int) { c.Tools.WriteMax = int64(v) }),
	}
}

func (a *app) environmentView(x, y, w int) {
	fields := toolFields(a.cfg)
	p := &a.prefs
	p.row = min(p.row, len(fields)-1)
	a.put(x+1, y, w-2, "运行环境    "+runtime.GOOS+" / "+runtime.GOARCH, white, ground, true)
	a.rule(x, y+1, w)
	step := 1
	if a.h >= 27 {
		step = 2
	}
	for i, f := range fields {
		top := y + 2 + i*step
		fg, bg := text, ground
		if i == p.row {
			fg, bg = white, active
			a.fill(x, top, w, 1, bg)
			a.put(x, top, 1, "▌", mint, bg, true)
		}
		val := f.value
		if f.display != "" {
			val = f.display
		}
		a.put(x+2, top, 23, f.label, fg, bg, true)
		a.put(x+27, top, w-28, val, mint, bg, false)
		a.hits = append(a.hits, hit{x, top, w, 1, func() { p.row = i; a.showEdit(f) }})
	}
	py := a.cfg.Tools.Python
	if py == "" {
		py = "python3"
	}
	path, err := exec.LookPath(py)
	if err != nil {
		path = "未找到 " + py
	}
	a.rule(x, a.h-6, w)
	a.put(x+1, a.h-5, w-2, "解释器    "+path, dim, ground, false)
	a.put(x+1, a.h-4, w-2, fields[p.row].hint, white, ground, false)
	a.put(x+1, a.h-3, w-2, "输出目录随当前会话切换。配置在重新打开项目后生效。", dim, ground, false)
	a.footer("← → 分类    ↑ ↓ 选择    Enter 修改    V 检查环境    Esc 返回", text)
}
