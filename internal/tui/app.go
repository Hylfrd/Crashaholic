// Package tui owns the terminal only. Project execution stays in internal/runtime.
package tui

import (
	"context"
	"reflect"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/service"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

type app struct {
	historyRows                    markdownCache
	expandMessages                 bool
	messageFold                    map[int64]bool
	expandTools                    bool
	toolFold                       map[int64]bool
	revealFold                     foldNode
	disconnected                   bool
	panelOptions                   *projectPanel
	modelMenu                      *sessionMenu
	tokenMenu                      *tokenDialog
	ctx                            context.Context
	cfg                            settings.Config
	screen                         tcell.Screen
	projects                       []service.ProjectState
	confirmStop                    bool
	stopping                       chan error
	pendingDelete                  *project.Info
	backend                        *backend
	board                          board
	lines                          []line
	progress                       turnProgress
	sending                        chan error
	preview                        chan service.HistoryEntry
	settings, pasted, quit         bool
	prefs                          preferences
	toolViewer                     *toolsViewerState
	compose                        composer
	clip                           chan clipResult
	action                         chan actionResult
	copyText                       func(context.Context, string) error
	saveDownload                   func(context.Context, project.ArtifactDownload) (string, error)
	menu, selected, member, scroll int
	form                           string
	draft                          editor
	note                           string
	hits                           []hit
	w, h                           int
	refreshing                     bool
	refreshCh                      chan refreshData
	lastAutoRefresh                time.Time
}

type refreshRequest struct {
	backend            *backend
	topicID, sessionID string
	expand             bool
	fold               map[int64]bool
}

type refreshData struct {
	backend          *backend
	board            board
	selected, member int
	sessionID        string
	lines            []line
	progress         turnProgress
	err              error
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
	a := &app{ctx: ctx, cfg: cfg, screen: s, clip: make(chan clipResult, 1), action: make(chan actionResult, 1), refreshCh: make(chan refreshData, 1)}
	defer a.close()
	defer a.resetComposer()
	a.list()
	events := make(chan tcell.Event, 32)
	done := make(chan struct{})
	defer close(done)
	go s.ChannelEvents(events, done)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	animation := time.NewTicker(250 * time.Millisecond)
	defer animation.Stop()
	var skipPaste bool
	a.draw()
	for !a.quit {
		select {
		case <-ctx.Done():
			return nil
		case err := <-a.stopping:
			a.stopping = nil
			a.confirmStop = false
			if err == nil {
				return nil
			}
			a.note = "未确认后台停止：" + err.Error()
		case err := <-a.sending:
			a.sending = nil
			if err != nil {
				a.note = "草稿已保留，重发前请核对会话。" + err.Error()
				break
			}
			a.resetComposer()
			a.form, a.draft, a.scroll = "", editor{}, 0
			a.refresh()
		case entry := <-a.preview:
			a.preview = nil
			if a.form != "" || a.panelOptions != nil || a.modelMenu != nil || entry.Position < 0 {
				continue
			}
			if entry.ID != a.progress.id {
				// A new turn's origin must be checked before showing any text.
				a.refresh()
			} else if entry.ActivityVersion != a.progress.activityVersion {
				// A short call may start and finish between preview polls.
				// Refresh just the selected history, not every project state.
				a.read()
			} else if !a.progress.update(entry) {
				continue
			}
		case <-animation.C:
			if a.stopping == nil && !a.animate() {
				continue
			}
		case result := <-a.clip:
			a.applyClip(result)
		case result := <-a.action:
			if result.err != nil {
				a.note = "操作失败：" + result.err.Error()
			} else {
				a.note = result.note
			}
		case result := <-a.prefs.pending:
			a.modelResponse(result)
		case data := <-a.refreshCh:
			a.refreshing = false
			a.applyRefresh(data)
		case <-tick.C:
			// The terminal owns uncommitted IME text and does not send a
			// composition-start event. Avoid moving its cursor on timer ticks.
			if a.form != "" || a.pendingDelete != nil || a.confirmStop || a.settings || a.toolViewer != nil || (a.panelOptions != nil && a.panelOptions.editing) {
				continue
			}
			if a.backend == nil {
				previous, note := a.projects, a.note
				a.list()
				if reflect.DeepEqual(previous, a.projects) && note == a.note {
					continue
				}
				break
			}
			if a.refreshing || time.Since(a.lastAutoRefresh) < 2*time.Second {
				continue
			}
			a.lastAutoRefresh = time.Now()
			a.refreshing = true
			req := a.captureRefresh()
			go func() { a.refreshCh <- a.fetchRefresh(req) }()
			continue
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			if a.sending != nil || skipPaste {
				// Freeze the submitted draft until the service accepts it. Don't
				// submit again on Enter or change attachments mid-transfer.
				if e, ok := ev.(*tcell.EventPaste); ok {
					skipPaste = e.Start()
				}
				if e, ok := ev.(*tcell.EventKey); ok && e.Key() == tcell.KeyCtrlC {
					return nil
				}
				continue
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

func (a *app) client() service.Client { return service.Client{Root: a.cfg.Root} }
func (a *app) list() {
	var state service.Status
	if err := a.client().Call(service.Request{Action: "status"}, &state); err != nil {
		a.disconnected = true
		a.note = err.Error()
		a.projects = nil
		a.menu = min(a.menu, projectOffset-1)
		return
	}
	if a.disconnected {
		a.note = "后台已连接"
		a.disconnected = false
	}
	selected := ""
	if i := a.menu - projectOffset; i >= 0 && i < len(a.projects) {
		selected = a.projects[i].ID
	}
	a.projects = state.Projects
	a.menu = min(a.menu, len(a.projects)+projectOffset-1)
	for i, p := range a.projects {
		if p.ID == selected {
			a.menu = i + projectOffset
		}
	}
}
func (a *app) close() {
	a.resetToolFolds()
	a.backend = nil
	a.board = board{}
	a.lines = nil
	a.messageFold = nil
	a.tokenMenu = nil
	a.progress = turnProgress{}
	a.preview = nil
	a.historyRows = markdownCache{}
}
func (a *app) open(name string) {
	a.backend = &backend{client: a.client(), id: name, cfg: a.cfg}
	a.selected, a.member, a.scroll = 0, 0, 0
	a.board = board{}
	a.expandMessages = false
	a.messageFold = nil
	a.expandTools = false
	a.tokenMenu = nil
	a.lines = nil
	a.refresh()
	if len(a.board.Topics) == 0 {
		a.close()
	}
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
	a.applyRefresh(a.fetchRefresh(a.captureRefresh()))
}

func (a *app) captureRefresh() refreshRequest {
	req := refreshRequest{backend: a.backend, expand: a.expandMessages}
	if a.backend == nil {
		return req
	}
	t, s := a.current()
	req.topicID, req.sessionID = t.ID, s.ID
	if len(a.messageFold) > 0 {
		req.fold = make(map[int64]bool, len(a.messageFold))
		for key, value := range a.messageFold {
			req.fold[key] = value
		}
	}
	return req
}

func (a *app) fetchRefresh(req refreshRequest) refreshData {
	data := refreshData{backend: req.backend, selected: -1, member: -1}
	if req.backend == nil {
		return data
	}
	raw, err := req.backend.snapshot()
	if err != nil {
		data.err = err
		return data
	}
	data.board = grouped(raw)
	data.selected, data.member = 0, 0
	for i, row := range data.board.Topics {
		if row.ID != req.topicID {
			continue
		}
		data.selected = i
		if i > 0 {
			data.member = -1
		}
		for j, member := range row.Sessions {
			if member.ID == req.sessionID {
				data.member = j
			}
		}
		break
	}
	if data.selected < 0 || data.selected >= len(data.board.Topics) {
		return data
	}
	topic := data.board.Topics[data.selected]
	if data.member < 0 || data.member >= len(topic.Sessions) {
		return data
	}
	session := topic.Sessions[data.member]
	if session.ID == "" {
		return data
	}
	data.sessionID = session.ID
	data.lines, data.progress, err = req.backend.history(session.ID, session.Override, data.board, req.expand, req.fold)
	data.err = err
	return data
}

func (a *app) applyRefresh(data refreshData) {
	if a.backend == nil {
		return
	}
	if data.backend != a.backend {
		return
	}
	if data.err != nil {
		a.disconnected = true
		a.board.Phase = "连接中断"
		a.note = "状态暂不可用，正在重新连接。Esc 返回首页"
		if len(a.board.Topics) == 0 {
			a.note = data.err.Error()
		}
		return
	}
	if a.disconnected {
		a.note = "后台已连接"
		a.disconnected = false
	}
	// The request carries the selection from when it started, but the user may
	// have moved with the arrow keys while snapshot/history were in flight.
	// Apply the new board around the selection that exists now; never let a
	// stale background refresh jump the viewport back to an older topic.
	currentTopic, currentSession := "", ""
	if a.selected >= 0 && a.selected < len(a.board.Topics) {
		topic := a.board.Topics[a.selected]
		currentTopic = topic.ID
		if a.member >= 0 && a.member < len(topic.Sessions) {
			currentSession = topic.Sessions[a.member].ID
		}
	}
	a.board = data.board
	if len(a.board.Topics) == 0 {
		a.selected, a.member = 0, 0
		a.lines, a.progress, a.preview = nil, turnProgress{}, nil
		return
	}
	selected := -1
	for i, topic := range a.board.Topics {
		if topic.ID == currentTopic {
			selected = i
			break
		}
	}
	if selected < 0 {
		if currentTopic == "" {
			selected = data.selected
		} else {
			selected = a.selected
		}
		selected = max(0, min(selected, len(a.board.Topics)-1))
	}
	member := -1
	if selected == 0 {
		if len(a.board.Topics[0].Sessions) > 0 {
			member = 0
		}
	} else if currentSession != "" {
		for i, session := range a.board.Topics[selected].Sessions {
			if session.ID == currentSession {
				member = i
				break
			}
		}
	}
	a.selected, a.member = selected, member
	_, current := a.current()
	if data.sessionID != "" && data.sessionID == current.ID {
		a.lines, a.progress, a.preview = data.lines, data.progress, nil
	}
}

func (a *app) read() {
	_, s := a.current()
	a.lines = nil
	a.preview = nil
	a.progress = turnProgress{}
	if s.ID == "" {
		return
	}
	lines, progress, err := a.backend.history(s.ID, s.Override, a.board, a.expandMessages, a.messageFold)
	if err != nil {
		a.note = err.Error()
		return
	}
	a.lines = lines
	a.progress = progress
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
	a.resetToolFolds()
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
		a.prefs = preferences{}
		a.note = ""
		if a.cfg.Root != "" {
			cfg, err := settings.Load(a.cfg.Root)
			if err != nil {
				a.note = err.Error()
				a.prefs = preferences{}
				return
			}
			a.cfg = cfg
		}
		a.settings = true
	case homeTools:
		a.openToolsViewer()
	case homeStop:
		a.confirmStop = true
		a.note = ""
		a.hits = nil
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
		if _, e := a.cfg.WithSessionModel(s.Role, s.Override).Model(s.Role); e != nil {
			a.note = "发送失败，草稿已保留。" + e.Error()
			return
		}
		if a.compose.cancel != nil {
			a.note = "请等剪贴板读取完成后再发送"
			return
		}
		req := service.Request{Action: "send", Command: service.Command{Session: s.ID, Message: value}, Uploads: a.compose.files}
		done := make(chan error, 1)
		a.sending = done
		b := a.backend
		go func() { done <- b.call(req, nil) }()
		return
	default:
		var p project.Info
		err = a.client().Call(service.Request{Action: "create", Project: value, Mode: a.form}, &p)
		if err == nil {
			a.list()
			a.open(p.ID)
			if a.backend != nil && p.Mode == "auto" {
				a.openProjectPanel()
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
	if a.confirmStop {
		if !a.pasted && a.stopping == nil {
			switch {
			case e.Rune() == 'y' || e.Rune() == 'Y':
				a.stopBackend()
			case e.Key() == tcell.KeyEscape || e.Key() == tcell.KeyEnter || e.Rune() == 'n' || e.Rune() == 'N' || e.Key() == tcell.KeyCtrlC:
				a.cancelStop()
			}
		}
		return
	}
	if a.pendingDelete != nil {
		if !a.pasted {
			switch {
			case e.Rune() == 'y' || e.Rune() == 'Y':
				a.finishDelete(true)
			case e.Key() == tcell.KeyEscape || e.Key() == tcell.KeyEnter || e.Rune() == 'n' || e.Rune() == 'N' || e.Key() == tcell.KeyCtrlC:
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
	if a.tokenMenu != nil {
		a.tokenKey(e)
		return
	}
	if a.toolViewer != nil {
		a.toolViewerKey(e)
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
		case k == tcell.KeyDelete:
			a.askHomeDelete(a.menu - projectOffset)
		case (r == 'p' || r == 'P') && a.menu >= projectOffset && a.menu-projectOffset < len(a.projects):
			id := a.projects[a.menu-projectOffset].ID
			if err := a.client().Call(service.Request{Action: "toggle", Project: id}, nil); err != nil {
				a.note = err.Error()
			}
			a.list()
		case k == tcell.KeyEscape:
			a.quit = true
		case r == 'x' || r == 'X':
			a.menuAction(homeStop)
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
		case r == 's' || r == 'S':
			a.menuAction(2)
		case r == 't' || r == 'T':
			a.menuAction(homeTools)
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
	case k == tcell.KeyUp:
		a.choose(a.selected-1, -1)
	case k == tcell.KeyDown || r == 'j':
		a.choose(a.selected+1, -1)
	case k == tcell.KeyHome:
		a.choose(0, 0)
	case r == 's' || r == 'S':
		a.openProjectPanel()
	case (r == 'h' || r == 'H') && s.ID != "":
		a.toggleMessages()
	case (r == 't' || r == 'T') && s.ID != "":
		a.toggleTools()
	case k == tcell.KeyPgUp && s.ID != "":
		a.scroll += max(1, a.h-12)
	case k == tcell.KeyPgDn && s.ID != "":
		a.scroll = max(0, a.scroll-max(1, a.h-12))
	case k == tcell.KeyEnd && s.ID != "":
		a.scroll = 0
	case r == 'l' && s.ID != "":
		a.openModels(s)
	case r == 'k' || r == 'K':
		a.openTokens()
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
	case r == 'p' || r == 'P':
		if err := a.backend.call(service.Request{Action: "toggle"}, nil); err != nil {
			a.note = err.Error()
		}
		a.refresh()
	}
}

func (a *app) mouse(e *tcell.EventMouse) {
	if (a.pendingDelete != nil || a.confirmStop) && e.Buttons() != tcell.Button1 {
		return
	}
	if a.panelOptions != nil && (e.Buttons() == tcell.WheelUp || e.Buttons() == tcell.WheelDown) {
		if !a.panelOptions.editing {
			k := tcell.KeyDown
			if e.Buttons() == tcell.WheelUp {
				k = tcell.KeyUp
			}
			a.projectKey(tcell.NewEventKey(k, 0, 0))
		}
		return
	}
	if a.settings {
		a.configMouse(e)
		return
	}
	if a.toolViewer != nil {
		a.toolViewerMouse(e)
		return
	}
	if d := a.tokenMenu; d != nil {
		x, y := e.Position()
		if e.Buttons() == tcell.Button1 && (x < d.x || x >= d.x+d.w || y < d.y || y >= d.y+d.h) {
			a.tokenMenu = nil
		}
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
