package tui

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

// A field edit changes the draft, never the live registry. Keep a separate
// entry point per type so switching back restores the user's previous value.
type toolForm struct {
	index, row                                    int
	kind, name, summary, command, module, service string
	members, python, args, allow, token, exposure string
	bind, guide, lifetime                         string
}

func (a *app) editTool(index int) {
	t := settings.Tool{Kind: "CLI"}
	if index >= 0 {
		t = a.cfg.Tools.List[index]
	}
	f := &toolForm{index: index, kind: t.Kind, name: t.Name, summary: t.Summary,
		members: strings.Join(t.Members, ", "), python: t.Python, allow: strings.Join(t.Allow, ", "),
		token: t.TokenEnv, exposure: t.Exposure, bind: "否", guide: t.Guide, lifetime: t.Lifetime}
	switch t.Kind {
	case "CLI":
		f.command = t.Path
	case "Python":
		f.module = t.Path
	case "MCP":
		f.service = t.Path
	}
	if t.Guide != "" {
		f.bind = "是"
	}
	if f.exposure == "" {
		f.exposure = "deferred"
	}
	if f.lifetime == "" {
		f.lifetime = "turn"
	}
	if len(t.Args) > 0 {
		data, _ := json.Marshal(t.Args)
		f.args = string(data)
	}
	a.prefs.form = f
	a.note = ""
}

func (f *toolForm) remote() bool {
	return strings.HasPrefix(f.service, "http://") || strings.HasPrefix(f.service, "https://")
}

func (f *toolForm) fields() []preference {
	var rows []preference
	add := func(label, hint string, dst *string, choices ...string) {
		field := preference{label: label, hint: hint, value: *dst, options: choices,
			submit: func(_ *app, v string) error {
				*dst = v
				return nil
			}}
		if len(choices) > 0 {
			field.format = func(s string) string {
				switch s {
				case "deferred":
					return "按需加载"
				case "direct":
					return "直接展示"
				case "turn":
					return "每轮新建"
				case "session":
					return "会话复用"
				}
				return s
			}
		}
		rows = append(rows, field)
	}
	add("类型", "", &f.kind, "CLI", "Python", "MCP")
	nameHint := "在工具列表中显示的名称"
	if f.kind == "MCP" {
		nameHint = "服务名，使用字母、数字、短横线或下划线"
	}
	add("名称", nameHint, &f.name)
	switch f.kind {
	case "CLI":
		add("命令路径", "命令名或可执行文件的绝对路径", &f.command)
		add("其他命令", "可选，同一工具的其他入口，用逗号分隔", &f.members)
	case "Python":
		add("模块名", "填写 import 使用的名称，例如 PIL", &f.module)
		add("解释器路径", "留空使用全局 Python", &f.python)
	case "MCP":
		add("服务地址或路径", "HTTP(S) 地址或本地启动程序", &f.service)
		if !f.remote() {
			add("启动参数", `可选，JSON 字符串数组，例如 ["mcp"]`, &f.args)
		}
		add("允许的方法", "服务提供的原始方法名，用逗号分隔", &f.allow)
		add("令牌变量", "可选，只填环境变量名，不填令牌", &f.token)
		add("展示方式", "", &f.exposure, "deferred", "direct")
		if !f.remote() {
			add("进程生命周期", "", &f.lifetime, "turn", "session")
		}
	}
	add("用途", "可选，简述何时使用该工具", &f.summary)
	add("绑定 Skill", "", &f.bind, "否", "是")
	if f.bind == "是" {
		add("Skill 路径", "SKILL.md 绝对路径或 config 内相对路径", &f.guide)
	}
	return rows
}

func toolValues(s string) []string {
	if s == "" {
		return nil
	}
	values := strings.Split(strings.ReplaceAll(s, "，", ","), ",")
	for i := range values {
		values[i] = strings.TrimSpace(values[i])
	}
	return values
}

func (f *toolForm) tool() (settings.Tool, error) {
	t := settings.Tool{Kind: f.kind, Name: f.name, Summary: f.summary}
	switch f.kind {
	case "CLI":
		t.Path, t.Members = f.command, toolValues(f.members)
	case "Python":
		t.Path, t.Python = f.module, f.python
	case "MCP":
		t.Path, t.Allow, t.TokenEnv, t.Exposure = f.service, toolValues(f.allow), f.token, f.exposure
		if !f.remote() && f.lifetime == "session" {
			t.Lifetime = "session"
		}
		if !f.remote() && f.args != "" {
			var args []any
			if json.Unmarshal([]byte(f.args), &args) != nil || args == nil {
				return t, errors.New("启动参数必须是 JSON 字符串数组")
			}
			for _, arg := range args {
				s, ok := arg.(string)
				if !ok {
					return t, errors.New("启动参数的每一项都必须是字符串")
				}
				t.Args = append(t.Args, s)
			}
		}
	}
	if f.bind == "是" {
		if f.guide == "" {
			return t, errors.New("请填写 SKILL.md 路径，或取消绑定")
		}
		t.Guide = f.guide
	}
	return t, nil
}

func (a *app) toolFormView(x, y, w int) {
	a.hits = nil
	f := a.prefs.form
	rows := f.fields()
	title := "添加工具"
	if f.index >= 0 {
		title = "编辑工具"
	}
	a.put(x+1, y, w-2, title, white, ground, true)
	a.rule(x, y+1, w)
	y += 2
	f.row = min(f.row, len(rows)-1)
	step := 1
	if y+2*len(rows) <= a.h-1 {
		step = 2
	}
	count := max(1, (a.h-y-1)/step)
	start := max(0, f.row-count+1)
	for i := start; i < min(len(rows), start+count); i++ {
		field := rows[i]
		top := y + (i-start)*step
		fg, bg := text, ground
		if f.row == i {
			fg, bg = white, active
			a.fill(x, top, w, 1, bg)
			a.put(x, top, 1, "▌", mint, bg, true)
		}
		a.put(x+2, top, 16, field.label, fg, bg, true)
		if len(field.options) != 0 {
			for j, option := range field.options {
				left := x + 20 + j*13
				color, background := fg, bg
				if field.value == option {
					color, background = ground, mint
				}
				a.fill(left, top, 12, 1, background)
				a.put(left+2, top, 10, field.optionText(option), color, background, true)
				a.hits = append(a.hits, hit{left, top, 12, 1, func() {
					f.row = i
					_ = field.submit(a, option)
				}})
			}
			continue
		}
		value := field.value
		if value == "" {
			value, fg = field.hint, dim
		} else if width := rw.StringWidth(value); width > w-22 && strings.Contains(field.label, "路径") {
			value = "…" + rw.TruncateLeft(value, width-w+23, "")
		}
		a.put(x+20, top, w-22, value, fg, bg, false)
		a.hits = append(a.hits, hit{x, top, w, 1, func() {
			f.row = i
			a.showEdit(field)
		}})
	}
	a.footer("↑↓ 选择   Enter 编辑   ←→ 切换选项   Ctrl+S 保存   Esc 取消", text)
}

func (a *app) toolFormKey(ev *tcell.EventKey) {
	f := a.prefs.form
	rows := f.fields()
	f.row = min(f.row, len(rows)-1)
	field := rows[f.row]
	switch ev.Key() {
	case tcell.KeyEscape:
		a.prefs.form = nil
	case tcell.KeyCtrlS:
		t, err := f.tool()
		if err == nil {
			err = a.saveTool(f.index, t)
		}
		if err != nil {
			a.note = err.Error()
		}
	case tcell.KeyUp, tcell.KeyBacktab:
		f.row = (f.row + len(rows) - 1) % len(rows)
	case tcell.KeyDown, tcell.KeyTab:
		f.row = (f.row + 1) % len(rows)
	case tcell.KeyHome:
		f.row = 0
	case tcell.KeyEnd:
		f.row = len(rows) - 1
	case tcell.KeyLeft, tcell.KeyRight:
		if n := len(field.options); n > 0 {
			step := 1
			if ev.Key() == tcell.KeyLeft {
				step = -1
			}
			i := slices.Index(field.options, field.value)
			_ = field.submit(a, field.options[(i+n+step)%n])
		}
	case tcell.KeyEnter:
		a.showEdit(field)
	}
}
