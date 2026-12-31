package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/autonomy"
	"github.com/Hylfrd/Crashaholic/internal/service"
	"github.com/gdamore/tcell/v2"
	rw "github.com/mattn/go-runewidth"
)

const (
	autoSettingDeadline = iota
	autoSettingEnvironments
	autoSettingSolvers
	autoSettingRule
	autoSettingHints
	autoSettingCount
)

type autoProjectPanel struct {
	before, next autonomy.RuntimeSettings
	provider     string
	row          int
	editing      bool
}

func (a *app) openAutoProjectPanel() {
	var settings autonomy.RuntimeSettings
	if err := a.backend.call(service.Request{Action: "auto-settings"}, &settings); err != nil {
		a.note = err.Error() + "；全局 Provider 连接在主页 设置 → 自动评测 中配置"
		return
	}
	a.autoPanel = &autoProjectPanel{
		before: settings, next: settings,
		provider: a.board.Auto.Provider,
	}
	a.note = ""
}

func (p *autoProjectPanel) deadline() string {
	if p.next.DeadlineMS <= 0 {
		return ""
	}
	return time.UnixMilli(p.next.DeadlineMS).In(time.Local).Format("2006-01-02 15:04")
}

func (p *autoProjectPanel) values() []string {
	hints := strconv.Itoa(p.next.DefaultHintLimit)
	if p.next.DefaultHintLimit == 0 {
		hints = "不限"
	}
	return []string{
		p.deadline(),
		strconv.Itoa(p.next.MaxEnvironments),
		strconv.Itoa(p.next.MaxSolvers),
		autoCompletionLabel(p.next.DefaultCompletionRule),
		hints,
	}
}

var autoSettingNames = []string{"截止时间", "环境上限", "Solver 上限", "默认完成规则", "默认 Hint 上限"}

func autoCompletionLabel(rule string) string {
	switch rule {
	case "any":
		return "任一 Flag 通过"
	case "all":
		return "Flag 数量全部通过"
	default:
		return "Provider 完成状态"
	}
}

func (p *autoProjectPanel) apply(value string) error {
	value = strings.TrimSpace(value)
	switch p.row {
	case autoSettingDeadline:
		if value == "" {
			p.next.DeadlineMS = 0
			return nil
		}
		t, err := time.ParseInLocation("2006-01-02 15:04", value, time.Local)
		if err != nil || t.UnixMilli() <= 0 {
			return fmt.Errorf("截止时间格式为 YYYY-MM-DD HH:MM")
		}
		p.next.DeadlineMS = t.UnixMilli()
	case autoSettingEnvironments:
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 100 {
			return fmt.Errorf("环境上限须为 1 到 100")
		}
		p.next.MaxEnvironments = n
	case autoSettingSolvers:
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 100 {
			return fmt.Errorf("Solver 上限须为 1 到 100")
		}
		p.next.MaxSolvers = n
	case autoSettingHints:
		if value == "不限" {
			value = "0"
		}
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 || n > 10000 {
			return fmt.Errorf("Hint 上限须为 0 到 10000；0 表示不限")
		}
		p.next.DefaultHintLimit = n
	}
	return nil
}

func (a *app) autoPanelApplyDraft() bool {
	p := a.autoPanel
	if p == nil || !p.editing {
		return false
	}
	if err := p.apply(string(a.draft.text)); err != nil {
		a.note = err.Error()
		return false
	}
	p.editing = false
	a.draft = editor{}
	a.note = ""
	return true
}

func (a *app) autoPanelKey(e *tcell.EventKey) {
	p := a.autoPanel
	k := e.Key()
	if p == nil {
		return
	}
	if a.pasted {
		if p.editing {
			a.draft.edit(e, true)
		}
		return
	}
	if k == tcell.KeyEscape {
		if p.editing {
			p.editing = false
			a.draft = editor{}
			return
		}
		a.autoPanel = nil
		return
	}
	if p.editing {
		switch k {
		case tcell.KeyEnter, tcell.KeyTab, tcell.KeyUp, tcell.KeyDown:
			a.autoPanelApplyDraft()
		default:
			a.draft.edit(e, false)
		}
		return
	}
	p.row = (p.row + autoSettingCount) % autoSettingCount
	switch k {
	case tcell.KeyUp:
		p.row = (p.row + autoSettingCount - 1) % autoSettingCount
	case tcell.KeyDown, tcell.KeyTab:
		p.row = (p.row + 1) % autoSettingCount
	case tcell.KeyBacktab:
		p.row = (p.row + autoSettingCount - 1) % autoSettingCount
	case tcell.KeyLeft, tcell.KeyRight:
		if p.row == autoSettingRule {
			order := []string{"provider", "any", "all"}
			i := 0
			for j := range order {
				if order[j] == p.next.DefaultCompletionRule {
					i = j
				}
			}
			if k == tcell.KeyLeft {
				i = (i + len(order) - 1) % len(order)
			} else {
				i = (i + 1) % len(order)
			}
			p.next.DefaultCompletionRule = order[i]
		}
	case tcell.KeyF2, tcell.KeyRune:
		if p.row != autoSettingRule {
			p.editing = true
			a.draft = editor{}
			value := p.values()[p.row]
			if value == "不限" {
				value = ""
			}
			a.draft.insert([]rune(value))
			a.draft.edit(tcell.NewEventKey(tcell.KeyCtrlA, 0, 0), false)
			if k == tcell.KeyRune {
				a.draft.edit(e, false)
			}
		}
	case tcell.KeyEnter:
		a.saveAutoPanel()
	}
}

func (a *app) saveAutoPanel() {
	p := a.autoPanel
	if p == nil {
		return
	}
	var result autonomy.RuntimeSettings
	err := a.backend.call(service.Request{
		Action: "auto-configure-settings", AutoSettings: p.next,
	}, &result)
	if err != nil {
		a.note = err.Error()
		return
	}
	p.before, p.next = result, result
	a.note = "自动评测设置已保存，多 Flag 规则与 Hint 上限已应用到当前题集"
	a.refresh()
}

func (a *app) drawAutoProjectPanel() {
	p := a.autoPanel
	if p == nil {
		return
	}
	a.hits = nil
	w := min(82, a.w-6)
	h := 17
	x, y := (a.w-w)/2, max(1, (a.h-h)/2)
	a.fill(x, y, w, h, panel)
	a.put(x, y, w, strings.Repeat("━", w), brand, panel, false)
	a.put(x+3, y+1, w-6, "自动评测设置 · "+a.board.Name, white, panel, true)
	status := "Provider " + p.provider + " · " + a.board.Phase
	if a.board.Auto.Error != "" {
		status += " · " + a.board.Auto.Error
	}
	a.put(x+3, y+3, w-6, status, mint, panel, false)
	values := p.values()
	for i, name := range autoSettingNames {
		top := y + 5 + i
		bg, fg := panel, text
		if p.row == i {
			bg, fg = active, white
			a.fill(x+2, top, w-4, 1, bg)
		}
		a.put(x+3, top, 22, name, fg, bg, true)
		if p.editing && p.row == i {
			a.fill(x+27, top, w-30, 1, panel)
			a.input(x+27, top, w-30)
		} else {
			a.put(x+27, top, w-30, values[i], fg, bg, false)
		}
	}
	a.put(x+3, y+12, w-6,
		"多 Flag 完成规则决定一题何时结束；Hint 上限 0 表示只受平台能力约束。设置应用到当前及后续同步的题目。",
		dim, panel, false)
	a.put(x+3, y+14, w-6, a.note, gold, panel, false)
	prefix := "↑↓ 选项    ←→ 切换规则    F2/字符 编辑    "
	if p.editing {
		prefix = "输入新值    Tab/Enter 确认本次编辑    Esc 取消    "
	}
	a.footer(prefix+"Enter 保存    Esc 返回", text)
	left := 2 + rw.StringWidth(prefix)
	a.hits = append(a.hits,
		hit{left, a.h - 1, 9, 1, func() { a.saveAutoPanel() }},
		hit{left + rw.StringWidth("Enter 保存") + 4, a.h - 1, 8, 1, func() { a.autoPanel = nil }},
	)
}
