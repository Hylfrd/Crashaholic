package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

type environmentEntry struct {
	key, name, version, path string
	module, missing          bool
}

type toolEnvironmentSnapshot struct {
	host string
	rows []environmentEntry
}

func environmentHost() string {
	system := runtime.GOOS
	if runtime.GOOS == "linux" {
		release, _ := os.ReadFile("/etc/os-release")
		for line := range strings.Lines(string(release)) {
			if name, ok := strings.CutPrefix(strings.TrimSpace(line), "PRETTY_NAME="); ok {
				system = strings.Trim(name, `"'`)
				break
			}
		}
		kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
		if strings.Contains(strings.ToLower(string(kernel)), "microsoft") {
			system += " · WSL"
		}
	}
	return fmt.Sprintf("%s · %s · %d CPU", system, runtime.GOARCH, runtime.NumCPU())
}

// Only resolve names on opening the page. A package's commands are never
// executed to obtain version strings; module checks require an explicit V.
func (m *toolMenu) environmentSnapshot() *toolEnvironmentSnapshot {
	if m.environment != nil {
		return m.environment
	}
	env := &toolEnvironmentSnapshot{host: environmentHost()}
	for _, l := range m.lines {
		e := l.entry
		if e == nil || e.Capability == nil || e.Disabled || e.Problem != "" {
			continue
		}
		c := e.Capability
		add := func(name, executable string, module bool) {
			path, err := exec.LookPath(executable)
			if err != nil {
				path = executable
			}
			env.rows = append(env.rows, environmentEntry{
				key: e.Key, name: name, version: c.Version, path: path, module: module, missing: err != nil,
			})
		}
		for _, cmd := range c.Commands {
			add(filepath.Base(cmd), cmd, false)
		}
		for _, mod := range c.Modules {
			add(mod, c.Python, true)
		}
	}
	m.environment = env
	return env
}

func (r environmentEntry) status(m *toolMenu) (string, tcell.Color) {
	if r.missing {
		return "未找到", gold
	}
	if !r.module {
		return "可见", green
	}
	check, ok := m.found[r.key]
	if !ok {
		return "待检查", dim
	}
	if slices.Contains(check.Missing, r.name) {
		return "未找到", gold
	}
	return "可见", green
}

func environmentSwitches(t settings.Tools) []preference {
	row := func(label string, disabled bool, set func(*settings.Tools, bool)) preference {
		value := "开启"
		if disabled {
			value = "关闭"
		}
		return preference{label: label, value: value, options: []string{"关闭", "开启"}, submit: func(a *app, v string) error {
			return a.saveTools(func(next *settings.Tools) { set(next, v == "关闭") })
		}}
	}
	return []preference{
		row("Linux Bash", t.DisableShell, func(t *settings.Tools, v bool) { t.DisableShell = v }),
		row("通用手册", t.DisableSkills, func(t *settings.Tools, v bool) { t.DisableSkills = v }),
		row("工具 MCP", t.DisableMCP, func(t *settings.Tools, v bool) { t.DisableMCP = v }),
	}
}

func (a *app) environmentKey(ev *tcell.EventKey) {
	m := a.toolList()
	p := &a.prefs
	switches := environmentSwitches(a.cfg.Tools)
	last := len(switches) + len(m.environmentSnapshot().rows) - 1
	switch ev.Key() {
	case tcell.KeyDown:
		p.row = min(p.row+1, last)
	case tcell.KeyUp:
		p.row = max(0, p.row-1)
	case tcell.KeyHome:
		p.row = 0
	case tcell.KeyEnd:
		p.row = last
	case tcell.KeyPgDn:
		p.row = min(p.row+max(1, a.h-13), last)
	case tcell.KeyPgUp:
		p.row = max(0, p.row-max(1, a.h-13))
	case tcell.KeyEnter:
		if p.row < len(switches) {
			a.showEdit(switches[p.row])
		}
	}
	if ev.Rune() == 'v' || ev.Rune() == 'V' {
		m.environment = nil
		a.checkTools(nil)
	}
}

func (a *app) environmentView(x, y, w int) {
	m := a.toolList()
	env := m.environmentSnapshot()
	p := &a.prefs
	switches := environmentSwitches(a.cfg.Tools)
	p.row = min(p.row, len(switches)+len(env.rows)-1)
	a.put(x+1, y, w-2, env.host, white, ground, true)
	y += 2
	for i, f := range switches {
		left := x + i*w/len(switches)
		size := x + (i+1)*w/len(switches) - left - 1
		fg, bg := text, panel
		if p.row == i {
			fg, bg = white, active
		}
		a.fill(left, y, size, 1, bg)
		a.put(left+1, y, size-8, f.label, fg, bg, true)
		a.put(left+size-6, y, 5, f.value, mint, bg, true)
		a.hits = append(a.hits, hit{left, y, size, 1, func() { p.row = i; a.showEdit(f) }})
	}
	y += 2
	selected := p.row - len(switches)
	number := fmt.Sprintf("%d 项", len(env.rows))
	if selected >= 0 {
		number = fmt.Sprintf("%d / %d", selected+1, len(env.rows))
	}
	a.put(x+1, y, w-16, "已启用的命令与模块", white, ground, true)
	a.put(x+w-13, y, 13, number, mint, ground, true)
	y++
	nameW, versionW := min(21, w/4), min(18, w/5)
	vx, px := x+2+nameW, x+2+nameW+versionW
	pw := x + w - 9 - px
	a.put(x+2, y, nameW, "名称", dim, ground, false)
	a.put(vx, y, versionW, "登记版本", dim, ground, false)
	a.put(px, y, pw, "路径 / Python 解释器", dim, ground, false)
	a.put(x+w-8, y, 8, "状态", dim, ground, false)
	a.rule(x, y+1, w)
	y += 2
	if len(env.rows) == 0 {
		message := "暂无已启用的命令或模块"
		if a.cfg.Tools.DisableShell {
			message = "Linux Bash 已关闭，开启后可查看工具入口"
		}
		a.put(x+2, y, w-4, message, dim, ground, false)
	}
	// Reserve detail lines before positioning the viewport. Otherwise a long
	// path on the last row disappears behind the footer on small terminals.
	var detail []mdRow
	if selected >= 0 {
		r := env.rows[selected]
		if rw.StringWidth(r.path) > pw || rw.StringWidth(r.version) >= versionW || rw.StringWidth(r.name) >= nameW-5 {
			label := strings.TrimSpace(r.name+" "+r.version) + "   " + r.path
			detail = wrapSpans(mdRow{{label, mdBody}}, w-4)
		}
	}
	n := max(1, a.h-y-1-len(detail))
	start := min(max(0, selected-n/2), max(0, len(env.rows)-n))
	for i := start; i < len(env.rows) && y < a.h-1; i++ {
		r := env.rows[i]
		fg, bg := text, ground
		if i == selected {
			fg, bg = white, active
			a.fill(x, y, w, 1, bg)
			a.put(x, y, 1, "▌", mint, bg, true)
		}
		name, path, version := r.name, r.path, r.version
		if r.module {
			name = "Py · " + name
		}
		if version == "" {
			version = "—"
		}
		if width := rw.StringWidth(path); width > pw {
			path = "…" + rw.TruncateLeft(path, width-pw+1, "")
		}
		status, color := r.status(m)
		a.put(x+2, y, nameW-1, name, fg, bg, true)
		a.put(vx, y, versionW-1, version, fg, bg, false)
		a.put(px, y, pw, path, fg, bg, false)
		a.put(x+w-8, y, 8, status, color, bg, false)
		a.hits = append(a.hits, hit{x, y, w, 1, func() { p.row = len(switches) + i }})
		y++
		if i == selected {
			for _, row := range detail {
				if len(row) == 0 || y >= a.h-1 {
					break
				}
				a.fill(x, y, w, 1, panel)
				a.put(x+2, y, w-4, row[0].value, mint, panel, false)
				y++
			}
		}
	}
	a.footer("← → 分类   ↑ ↓ 选择   Enter 开关   V 检查   PgUp/Dn 翻页   Esc 主页", text)
}
