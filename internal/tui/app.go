// Package tui owns the terminal only. Project execution stays in internal/runtime.
package tui

import (
	"context"
	"reflect"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

type app struct {
	historyRows                    markdownCache
	expandMessages                 bool
	panelOptions                   *projectPanel
	modelMenu                      *sessionMenu
	ctx                            context.Context
	cfg                            settings.Config
	screen                         tcell.Screen
	projects                       []project.Info
	pendingDelete                  *project.Info
	backend                        *backend
	board                          board
	lines                          []line
	settings, pasted, quit         bool
	prefs                          preferences
	compose                        composer
	clip                           chan clipResult
	menu, selected, member, scroll int
	form                           string
	draft                          editor
	note                           string
	hits                           []hit
	w, h                           int
}

type hit struct {
	x, y, w, h int
	fn         func()
}

func Run(ctx context.Context, cfg settings.Config) error {
	s, err := terminalScreen()
	if err != nil {
		return err
	}
	if err = s.Init(); err != nil {
		return err
	}
	defer s.Fini()
	s.EnableMouse(tcell.MouseDragEvents)
	s.EnablePaste()
	a := &app{ctx: ctx, cfg: cfg, screen: s, clip: make(chan clipResult, 1)}
	defer a.close()
	defer a.resetComposer()
	a.list()
	events := make(chan tcell.Event, 32)
	done := make(chan struct{})
	defer close(done)
	go s.ChannelEvents(events, done)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	a.draw()
	for !a.quit {
		select {
		case <-ctx.Done():
			return nil
		case result := <-a.clip:
			a.applyClip(result)
		case result := <-a.prefs.pending:
			a.modelResponse(result)
		case result := <-a.prefs.checking:
			a.prefs.cancel()
			a.prefs.checking, a.prefs.cancel = nil, nil
			if result.found != nil {
				a.toolList().found = result.found
			}
			a.note = result.note
		case <-tick.C:
			// The terminal owns uncommitted IME text and does not send a
			// composition-start event. Avoid moving its cursor on timer ticks.
			if a.backend == nil || a.form != "" || (a.panelOptions != nil && a.panelOptions.editing) {
				continue
			}
			previous, lines, note := a.board, a.lines, a.note
			a.refresh()
			if note == a.note && reflect.DeepEqual(previous, a.board) && reflect.DeepEqual(lines, a.lines) && a.panelOptions == nil {
				continue
			}
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			switch e := ev.(type) {
			case *tcell.EventKey:
				a.key(terminalKey(e))
			case *tcell.EventPaste:
				a.paste(e.Start())
			case *tcell.EventMouse:
				a.mouse(e)
			case *tcell.EventResize:
				s.Sync()
			}
		}
		if !a.pasted && !a.quit && len(events) == 0 {
			a.draw()
		}
	}
	return nil
}

func (a *app) list() {
	projects, err := project.List(a.cfg.Root)
	if err != nil {
		a.note = err.Error()
		return
	}
	a.projects = projects
	a.menu = min(a.menu, len(projects)+projectOffset-1)
}
func (a *app) close() {
	if a.backend != nil {
		a.backend.close()
		a.backend = nil
	}
}
func (a *app) open(name string) {
	b, err := openProject(a.ctx, a.cfg, name)
	if err != nil {
		a.note = err.Error()
		return
	}
	a.backend = b
	a.selected, a.member, a.scroll = 0, 0, 0
	a.board = board{}
	a.expandMessages = false
	a.lines = nil
	a.refresh()
}

func (a *app) current() (topic, session) {
	if a.selected >= len(a.board.Topics) {
		return topic{}, session{}
	}
	t := a.board.Topics[a.selected]
	if a.member < 0 || a.member >= len(t.Sessions) {
		return t, session{}
	}
	return t, t.Sessions[a.member]
}

func (a *app) refresh() {
	if a.backend == nil {
		return
	}
	t, s := a.current()
	b, err := a.backend.snapshot()
	if err != nil {
		a.note = err.Error()
		return
	}
	a.board = grouped(b)
	a.selected, a.member = 0, 0
	for i, row := range a.board.Topics {
		if row.ID == t.ID {
			a.selected = i
			if i > 0 {
				a.member = -1
			}
			for j, m := range row.Sessions {
				if m.ID == s.ID {
					a.member = j
				}
			}
			break
		}
	}
	a.read()
}

func (a *app) read() {
	_, s := a.current()
	a.lines = nil
	if s.ID == "" {
		return
	}
	lines, err := a.backend.history(s.ID, s.Override, a.board, a.expandMessages)
	if err != nil {
		a.note = err.Error()
		return
	}
	a.lines = lines
}

func (a *app) choose(index, member int) {
	if index < 0 || index >= len(a.board.Topics) {
		return
	}
	a.selected = index
	teams := a.board.Topics[index].Sessions
	a.member = max(-1, min(member, len(teams)-1))
	if index == 0 {
		a.member = 0
	}
	a.scroll = 0
	a.read()
}
func (a *app) begin(form string) {
	a.resetComposer()
	a.form = form
	a.draft = editor{}
	a.note = ""
}
func (a *app) menuAction(i int) {
	a.menu = i
	switch i {
	case 0:
		a.begin("manual")
	case 1:
		a.begin("auto")
	case 2:
		a.settings = true
	default:
		a.open(a.projects[i-projectOffset].ID)
	}
}
func (a *app) submit() {
	value := strings.TrimSpace(string(a.draft.text))
	if value == "" && len(a.compose.files) == 0 {
		a.note = "请先填写内容"
		return
	}
	var err error
	switch a.form {
	case "chat":
		_, s := a.current()
		if isContestDocument(value) {
			if s.Role != "main" || len(a.compose.files) != 0 {
				a.note = "请在项目的 Main 中单独粘贴 MCP 配置"
				return
			}
			cfg, e := a.backend.rt.ImportContestJSON(value)
			if e != nil {
				a.note = e.Error()
				return
			}
			a.cfg = cfg
			a.refresh()
			a.note = "项目 MCP 已保存，按 S 查看配置"
			break
		}
		if _, e := a.cfg.WithSessionModel(s.Role, s.Override).Model(s.Role); e != nil {
			a.note = "发送失败，草稿已保留。" + e.Error()
			return
		}
		_, err = a.backend.rt.SendFiles(s.ID, value, a.compose.files)
		if err == nil {
			a.scroll = 0
			a.refresh()
		}
	default:
		var p *project.Project
		p, err = project.Create(a.cfg.Root, value, a.form)
		if err == nil {
			err = p.Close()
			a.list()
			if err == nil {
				a.open(p.Info.ID)
				if a.backend != nil && p.Info.Mode == "auto" {
					a.openProjectPanel()
				}
			}
		}
	}
	if err != nil {
		a.note = err.Error()
		return
	}
	a.resetComposer()
	a.form = ""
	a.draft = editor{}
}

func (a *app) key(e *tcell.EventKey) {
	if a.pendingDelete != nil {
		if !a.pasted {
			switch {
			case e.Rune() == 'y' || e.Rune() == 'Y':
				a.finishDelete(true)
			case e.Key() == tcell.KeyEscape || e.Rune() == 'n' || e.Rune() == 'N' || e.Key() == tcell.KeyCtrlC:
				a.finishDelete(false)
			}
		}
		return
	}
	if a.panelOptions != nil {
		a.projectKey(e)
		return
	}
	if a.modelMenu != nil {
		a.modelKey(e)
		return
	}
	if !a.pasted && a.editShortcut(e) {
		return
	}
	if a.settings {
		a.configKey(e)
		return
	}
	k, r := e.Key(), e.Rune()
	if a.pasted && a.form == "chat" {
		a.pasteKey(e)
		return
	}
	if a.pasted {
		if a.form != "" && (k == tcell.KeyRune || k == tcell.KeyEnter || k == tcell.KeyTab) {
			a.draft.edit(e, true)
		}
		return
	}
	a.note = ""
	if k == tcell.KeyCtrlC {
		a.quit = true
		return
	}
	if a.form == "chat" && (a.attachmentKey(e) || a.draftKey(e)) {
		return
	}
	if a.form != "" {
		switch {
		case k == tcell.KeyEscape:
			a.begin("")
		case k == tcell.KeyEnter:
			a.submit()
		default:
			a.draft.edit(e, false)
		}
		return
	}
	if a.backend == nil {
		switch {
		case k == tcell.KeyDelete && a.menu >= projectOffset:
			a.askDelete(a.menu - projectOffset)
		case k == tcell.KeyEscape || r == 'q':
			a.quit = true
		case k == tcell.KeyLeft && a.menu >= projectOffset:
			a.menu = min(projectOffset-1, a.menu-projectOffset)
		case k == tcell.KeyRight && len(a.projects) > 0 && a.menu < projectOffset:
			a.menu = projectOffset + min(a.menu, len(a.projects)-1)
		case k == tcell.KeyUp || r == 'k':
			a.menu = max(0, a.menu-1)
		case k == tcell.KeyDown || r == 'j':
			a.menu = min(len(a.projects)+projectOffset-1, a.menu+1)
		case k == tcell.KeyEnter:
			a.menuAction(a.menu)
		case r == 'm':
			a.menuAction(0)
		case r == 'a':
			a.menuAction(1)
		case r == 's':
			a.menuAction(2)
		case r == 'r':
			a.list()
		}
		return
	}
	t, s := a.current()
	count := len(t.Sessions) + 1
	switch {
	case k == tcell.KeyEscape && a.selected > 0 && a.member >= 0:
		a.choose(a.selected, -1)
	case k == tcell.KeyEscape || r == 'q':

		a.close()
		a.list()
	case k == tcell.KeyUp || r == 'k':
		a.choose(a.selected-1, -1)
	case k == tcell.KeyDown || r == 'j':
		a.choose(a.selected+1, -1)
	case k == tcell.KeyHome || r == 'm':
		a.choose(0, 0)
	case r == 's':
		a.openProjectPanel()
	case r == 'h' && s.ID != "":
		a.expandMessages = !a.expandMessages
		a.scroll = 0
		a.read()
	case r == 'l' && s.ID != "":
		a.openModels(s)
	case k == tcell.KeyRight || k == tcell.KeyTab:
		a.choose(a.selected, (a.member+2)%count-1)
	case k == tcell.KeyLeft || k == tcell.KeyBacktab:
		a.choose(a.selected, (a.member+count)%count-1)
	case k == tcell.KeyEnter && a.member < 0 && len(t.Sessions) > 0:
		a.choose(a.selected, focus(t))
	case (k == tcell.KeyCtrlG || r == '@') && s.ID != "":
		a.begin("chat")
		a.attachmentKey(e)
	case (k == tcell.KeyEnter || r == 'i') && s.ID != "":
		a.begin("chat")
	case r == 'p':
		if err := a.backend.pause(!a.board.Paused); err != nil {
			a.note = err.Error()
		}
		a.refresh()
	}
}

func (a *app) mouse(e *tcell.EventMouse) {
	if a.pendingDelete != nil && e.Buttons() != tcell.Button1 {
		return
	}
	if a.settings {
		a.configMouse(e)
		return
	}
	if a.form != "" {
		if a.form == "chat" && a.compose.path == nil && a.compose.pickCaret != nil {
			if e.Buttons() == tcell.Button1 {
				x, y := e.Position()
				a.compose.pickCaret(x, y, a.compose.dragging || e.Modifiers()&tcell.ModShift != 0)
				a.compose.dragging = true
			} else {
				a.compose.dragging = false
			}
		}
		return
	}
	x, y := e.Position()
	switch e.Buttons() {
	case tcell.Button1:
		for _, h := range a.hits {
			if x >= h.x && x < h.x+h.w && y >= h.y && y < h.y+h.h {
				h.fn()
				return
			}
		}
	case tcell.WheelUp, tcell.WheelDown:
		step := 1
		if e.Buttons() == tcell.WheelUp {
			step = -1
		}
		if a.backend == nil {
			a.menu = min(len(a.projects)+projectOffset-1, max(0, a.menu+step))
		} else if x < a.side() {
			a.choose(a.selected+step, -1)
		} else if a.member < 0 {
			a.scroll = max(0, a.scroll+step)
		} else {
			a.scroll = max(0, a.scroll-step*3)
		}
	}
}
