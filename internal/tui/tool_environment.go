package tui

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	rw "github.com/mattn/go-runewidth"
)

var runtimeLabels = map[string]string{
	"shell": "Shell", "python3": "Python", "java": "Java", "node": "Node.js", "go": "Go",
	"gcc": "GCC", "g++": "G++", "rustc": "Rust", "dotnet": ".NET",
	"pwsh": "PowerShell", "ruby": "Ruby", "php": "PHP", "perl": "Perl", "lua": "Lua",
	"deno": "Deno", "bun": "Bun", "cargo": "Cargo", "javac": "Javac", "mvn": "Maven",
	"gradle": "Gradle", "clang": "Clang", "clang++": "Clang++", "make": "Make",
	"cmake": "CMake", "ninja": "Ninja", "git": "Git", "sqlite3": "SQLite",
}

func runtimeLabel(key string) string {
	if label := runtimeLabels[key]; label != "" {
		return label
	}
	return key
}

func (a *app) detectEnvironment() {
	paths := make([]string, len(settings.RuntimeCommands))
	for i, key := range settings.RuntimeCommands {
		path, err := exec.LookPath(a.cfg.Tools.Command(key))
		if err != nil {
			path = "未找到"
		}
		paths[i] = path
	}
	a.prefs.paths = paths
}

func (a *app) environmentView(x, y, w int) {
	p := &a.prefs
	n := a.toolCount()
	p.row = max(0, min(p.row, n-1))
	a.put(x+2, y, 19, "环境", dim, ground, true)
	a.put(x+22, y, w-35, "可执行文件路径", dim, ground, true)
	a.put(x+w-12, y, 12, fmt.Sprintf("%d / %d", p.row+1, n), dim, ground, false)
	a.rule(x, y+1, w)
	y += 2
	rows := max(1, a.h-y-1)
	start := min(max(0, p.row-rows/2), max(0, n-rows))
	for i := start; i < min(n, start+rows); i++ {
		key := settings.RuntimeCommands[i]
		label := runtimeLabel(key)
		top := y + i - start
		fg, bg := text, ground
		if i == p.row {
			bg, fg = active, white
			a.fill(x, top, w, 1, bg)
			a.put(x, top, 1, "▌", mint, bg, true)
		}
		path := a.cfg.Tools.Environment[key]
		if p.paths != nil {
			path = p.paths[i]
		} else if path == "" {
			path = "—"
		}
		width := w - 23
		if l := rw.StringWidth(path); l > width {
			path = "…" + rw.TruncateLeft(path, l-width+1, "")
		}
		a.put(x+2, top, 18, label, fg, bg, true)
		a.put(x+22, top, width, path, fg, bg, false)
		a.hits = append(a.hits, hit{x, top, w, 1, func() { p.row = i }})
	}
	a.footer("←→ 切页   Enter 编辑   D 自动检测   Esc 返回", text)
}

func (a *app) editEnvironment(index int) {
	key := settings.RuntimeCommands[index]
	current := a.cfg.Tools.Environment[key]
	edit := preference{label: runtimeLabel(key), value: current, hint: "填写可执行文件的绝对路径，留空恢复自动检测", submit: func(a *app, path string) error {
		if path != "" {
			if !filepath.IsAbs(path) {
				return fmt.Errorf("请填写绝对路径")
			}
			if _, err := exec.LookPath(path); err != nil {
				return fmt.Errorf("找不到可执行文件：%s", path)
			}
		}
		err := a.saveTools(func(t *settings.Tools) {
			if path == "" {
				delete(t.Environment, key)
				return
			}
			if t.Environment == nil {
				t.Environment = make(map[string]string)
			}
			t.Environment[key] = path
		})
		if err == nil && a.prefs.paths != nil {
			if path == "" {
				path = "—"
			}
			a.prefs.paths[index] = path
		}
		return err
	}}
	if key != "shell" {
		a.showEdit(edit)
		return
	}
	const auto, custom = "自动检测", "自定义路径…"
	options := append([]string{auto}, a.cfg.Tools.DetectShells()...)
	selected := auto
	if current != "" {
		if path, err := exec.LookPath(current); err == nil {
			selected = path
			if !slices.Contains(options, path) {
				options = append(options, path)
			}
		}
	}
	a.showEdit(preference{label: "选择 Shell", options: append(options, custom), value: selected, submit: func(a *app, path string) error {
		switch path {
		case auto:
			path = ""
		case custom:
			a.showEdit(edit)
			return nil
		}
		return edit.submit(a, path)
	}})
}
