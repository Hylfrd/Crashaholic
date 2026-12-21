// Package runtime coordinates local projects. The CLI and future TUI use the same
// queue and durable event stream. A main turn never owns challenge cancellation.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/settings"
)

type Runner func(context.Context, agent.Config, agent.LocalTurn) (string, error)
type Runtime struct {
	ext    extensions
	P      *project.Project
	Config settings.Config
	run    Runner
	ctx    context.Context
	cancel context.CancelCauseFunc
	mu     sync.Mutex
	// One writer per Session, even if new messages arrive during a tool call.
	active         map[string]runningTurn
	jobs           map[string]*shellTask
	wake           chan struct{}
	network        chan struct{}
	wg             sync.WaitGroup
	paused         bool
	managed        bool
	startupCursor  int64
	windowOpen     bool
	exchangeCancel context.CancelFunc
	syncErrors     map[string]string
}

type runningTurn struct {
	preview *livePreview
	session project.Session
	cancel  context.CancelCauseFunc
	profile string
}

const tables = `
CREATE TABLE IF NOT EXISTS challenge_control(challenge_id TEXT PRIMARY KEY REFERENCES challenges(id),paused INTEGER NOT NULL DEFAULT 0,reason TEXT NOT NULL DEFAULT '',detail TEXT NOT NULL DEFAULT '',solvers INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS options(id INTEGER PRIMARY KEY CHECK(id=1),paused INTEGER NOT NULL DEFAULT 0,server TEXT NOT NULL DEFAULT '',start_ms INTEGER NOT NULL DEFAULT 0,end_ms INTEGER NOT NULL DEFAULT 0,writeups INTEGER NOT NULL DEFAULT 1,discovery TEXT NOT NULL DEFAULT '');

CREATE TABLE IF NOT EXISTS turns(
 id INTEGER PRIMARY KEY,session_id TEXT NOT NULL REFERENCES sessions(id), message TEXT NOT NULL,
 status TEXT NOT NULL DEFAULT 'queued', result TEXT NOT NULL DEFAULT '', queued_ms INTEGER NOT NULL,
 started_ms INTEGER, finished_ms INTEGER, request_key TEXT UNIQUE);
CREATE INDEX IF NOT EXISTS pending ON turns(status,id);
CREATE INDEX IF NOT EXISTS session_pending ON turns(session_id,id) WHERE status='queued';
CREATE TABLE IF NOT EXISTS scope_changes(
 id TEXT PRIMARY KEY,session_id TEXT NOT NULL REFERENCES sessions(id),version INTEGER NOT NULL,
 scope TEXT NOT NULL,objective TEXT NOT NULL,confirmed_ms INTEGER);
CREATE INDEX IF NOT EXISTS scopes_by_session ON scope_changes(session_id,version);
CREATE TABLE IF NOT EXISTS turn_versions(turn_id INTEGER PRIMARY KEY REFERENCES turns(id),version INTEGER NOT NULL);
UPDATE turns SET status='interrupted',result='上次运行中断，未重放原请求。',finished_ms=unixepoch()*1000 WHERE status='running';
CREATE TABLE IF NOT EXISTS usage(challenge_id TEXT PRIMARY KEY, calls INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS session_models(session_id TEXT PRIMARY KEY REFERENCES sessions(id),profile TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS platform_targets(challenge_id TEXT PRIMARY KEY REFERENCES challenges(id),server TEXT NOT NULL,external_id TEXT NOT NULL,UNIQUE(server,external_id));
`

func Open(parent context.Context, p *project.Project, c settings.Config, run Runner) (*Runtime, error) {
	return openRuntime(parent, p, c, run, false)
}

// OpenPaused is the service cold-start path. Disarm before workers see
// any saved queue or schedule; attaching a client never calls this again.
func OpenPaused(parent context.Context, p *project.Project, c settings.Config, run Runner) (*Runtime, error) {
	return openRuntime(parent, p, c, run, true)
}

func openRuntime(parent context.Context, p *project.Project, c settings.Config, run Runner, managed bool) (*Runtime, error) {
	if _, e := p.DB.Exec(tables); e != nil {
		return nil, e
	}
	if _, e := p.DB.Exec("INSERT OR IGNORE INTO options(id,writeups) VALUES(1,?)", p.Info.Mode == "manual"); e != nil {
		return nil, e
	}
	// Without a schedule an automatic contest only runs for the current
	// interactive session. Never inherit an old start after a crash or reopen.
	if managed {
		if _, e := p.DB.Exec("UPDATE options SET paused=1"); e != nil {
			return nil, e
		}
	} else if p.Info.Mode == "auto" {
		if _, e := p.DB.Exec("UPDATE options SET paused=1 WHERE start_ms=0 AND end_ms=0"); e != nil {
			return nil, e
		}
	}
	var zoneExists bool
	if err := p.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('options') WHERE name='zone')").Scan(&zoneExists); err != nil {
		return nil, err
	}
	if !zoneExists {
		if _, err := p.DB.Exec("ALTER TABLE options ADD COLUMN zone TEXT NOT NULL DEFAULT 'Asia/Shanghai'"); err != nil {
			return nil, err
		}
	}
	if err := initTokenUsage(p.DB); err != nil {
		return nil, err
	}
	var paused bool
	if err := p.DB.QueryRow("SELECT paused FROM options").Scan(&paused); err != nil {
		return nil, err
	}
	if run == nil {
		run = agent.RunLocal
	}
	ctx, cancel := context.WithCancelCause(parent)
	r := &Runtime{P: p, Config: c, run: run, ctx: ctx, cancel: cancel, paused: paused, active: map[string]runningTurn{}, wake: make(chan struct{}, 1), network: make(chan struct{}, 1)}
	r.managed = managed
	if managed {
		if e := p.DB.QueryRow("SELECT coalesce(max(id),0) FROM turns").Scan(&r.startupCursor); e != nil {
			cancel(e)
			return nil, e
		}
	}
	r.ext.packs = c.Bundles()
	r.ext.availability = settings.CheckCapabilities(ctx, r.ext.packs)
	if err := r.recoverInputs(); err != nil {
		cancel(err)
		return nil, err
	}
	r.wg.Add(2)
	go r.loop()
	go r.exchange()
	r.signal()
	return r, nil
}
func (r *Runtime) Close() { r.cancel(agent.AbortShutdown); r.wg.Wait() }
func pulse(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}
func (r *Runtime) signal() { pulse(r.wake); pulse(r.network) }
func (r *Runtime) mainEvent(kind string, s project.Session, detail string) error {
	return r.P.Emit(kind, s.ChallengeID, s.ID, detail)
}

func (r *Runtime) Import(in project.Input) (project.Challenge, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.P.Info.Mode == "auto" && !(in.Source == "manual" && in.ExternalID == "") && !r.live(in.Source) {
		return project.Challenge{}, false, errors.New("contest is not live or source changed")
	}
	c, changed, err := r.P.Import(in)
	if err != nil {
		return c, false, err
	}
	err = r.intake(c)
	return c, changed, err
}
func (r *Runtime) recoverInputs() error {
	all, err := r.P.Challenges()
	if err != nil {
		return err
	}
	for _, c := range all {
		if err := r.intake(c); err != nil {
			return err
		}
	}
	return nil
}

// One triage session and one intake message per source revision. A restart
// between publishing the files and queuing the turn repairs the missing turn.
func (r *Runtime) intake(c project.Challenge) error {
	if _, err := r.P.DB.Exec("INSERT OR IGNORE INTO challenge_control(challenge_id) VALUES(?)", c.ID); err != nil {
		return err
	}
	key := fmt.Sprintf("intake:%s:%d", c.ID, c.Version)
	var seen int
	if e := r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE request_key=?", key).Scan(&seen); e != nil || seen > 0 {
		return e
	}
	sessions, err := r.P.Sessions(c.ID)
	if err != nil {
		return err
	}
	var s project.Session
	for _, v := range sessions {
		if v.Role == "triage" {
			s = v
			break
		}
	}
	if s.ID == "" {
		s, err = r.P.NewSession(c.ID, r.P.Info.MainID, "triage")
		if err != nil {
			return err
		}
	}
	msg := fmt.Sprintf("题目 %s (%s) 已收到第 %d 版材料。请盘点 source，按需求分派。", c.Name, c.Category, c.Version)
	if c.Version > 1 {
		// A version change never replays old queued assignments or reports.
		if _, err = r.P.DB.Exec(`UPDATE challenge_control SET reason='',detail='' WHERE challenge_id=? AND reason IN ('complete','needs_human') AND NOT EXISTS(SELECT 1 FROM current_flags WHERE challenge_id=? AND status='ACCEPTED')`, c.ID, c.ID); err != nil {
			return err
		}
		if _, err = r.P.DB.Exec(`UPDATE turns SET status='superseded',finished_ms=? WHERE status='queued' AND session_id IN (SELECT id FROM sessions WHERE challenge_id=? AND version<>?) AND coalesce(request_key,'') NOT LIKE 'user:%' AND coalesce(request_key,'') NOT LIKE 'upload:%'`, time.Now().UnixMilli(), c.ID, c.Version); err != nil {
			return err
		}
		for _, other := range sessions {
			if other.ID != s.ID {
				r.mainEvent("source_available", other, msg)
			}
		}
	}
	_, err = r.enqueue(s, msg, key)
	return err
}

const insertTurn = "INSERT INTO turns(session_id,message,queued_ms,request_key) VALUES(?,?,?,NULLIF(?,'')) ON CONFLICT(request_key) DO NOTHING"

func (r *Runtime) resumeWithMessage(s project.Session, msg, key string) (int64, error) {
	o, err := r.Options()
	if err != nil {
		return 0, err
	}
	tx, err := r.P.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	var id int64
	if err = tx.QueryRow(insertTurn+" RETURNING id", s.ID, msg, now, key).Scan(&id); err != nil {
		return 0, err
	}
	if _, err = tx.Exec("UPDATE options SET paused=0 WHERE id=1"); err != nil {
		return 0, err
	}
	if _, err = tx.Exec("INSERT INTO events(created_ms,kind,challenge_id,session_id,detail) VALUES(?, 'pause_changed','',?,'false'),(?,'queued','',?,'main')", now, s.ID, now, s.ID); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	o.Paused = false
	r.paused = false
	r.syncSchedule(o)
	r.signal()
	return id, nil
}

func (r *Runtime) enqueue(s project.Session, msg, key string) (int64, error) {
	if strings.TrimSpace(msg) == "" || len(msg) > 1<<20 {
		return 0, errors.New("empty or oversized message")
	}
	if r.ctx.Err() != nil {
		return 0, r.ctx.Err()
	}
	// Only a fresh, valid client message to manual Main acts like pressing P.
	// Persist both changes together; a failed upload or insert must not resume anything.
	if s.Role == "main" && r.P.Info.Mode == "manual" && userTurn(key) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.paused {
			return r.resumeWithMessage(s, msg, key)
		}
	}
	res, err := r.P.DB.Exec(insertTurn, s.ID, msg, time.Now().UnixMilli(), key)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil
	}
	id, _ := res.LastInsertId()
	r.mainEvent("queued", s, s.Role)
	pulse(r.wake)
	return id, nil
}
func (r *Runtime) Send(id, msg string) (int64, error) {
	if id == "" || id == "main" {
		id = r.P.Info.MainID
	}
	s, err := r.P.Session(id)
	if err != nil {
		return 0, err
	}
	return r.enqueue(s, msg, "")
}
func (r *Runtime) Pause(pause bool) error {
	return r.setPaused(pause, false)
}

// PauseFromUI receives the explicit start/stop key in the local terminal.
func (r *Runtime) PauseFromUI(pause bool) error {
	return r.setPaused(pause, true)
}

func (r *Runtime) setPaused(pause, user bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.Options()
	if err != nil {
		return err
	}
	if o.Paused == pause {
		return nil
	}
	if r.managed && !pause && !user {
		return errors.New("项目暂停中，请由用户按 P 启动")
	}
	if !pause && r.P.Info.Mode == "auto" {
		if _, ok := r.Config.Servers[o.Server]; o.Server == "" || !ok {
			return errors.New("请按 S 选择有效的比赛 MCP 服务")
		}
		if o.Unscheduled() {
			return errors.New("请按 S 设置比赛起止时间")
		}
		if time.Now().UnixMilli() >= o.End {
			return errors.New("赛程已结束，请按 S 核对时间")
		}
	}
	if _, e := r.P.DB.Exec("UPDATE options SET paused=?", pause); e != nil {
		return e
	}
	r.paused = pause
	o.Paused = pause
	r.syncSchedule(o)
	r.signal()
	return r.P.Emit("pause_changed", "", r.P.Info.MainID, fmt.Sprint(pause))
}
func (r *Runtime) Stop(id string) error {
	if id == "main" {
		id = r.P.Info.MainID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.active[id]; ok {
		f.cancel(agent.AbortChatStoppedByUser)
	}
	if id == "" {
		return errors.New("missing session id")
	}
	r.stopJobs("", id)
	_, err := r.P.DB.Exec("UPDATE turns SET status='cancelled',result='会话已停止，排队消息未执行。',finished_ms=? WHERE session_id=? AND status='queued'", time.Now().UnixMilli(), id)
	return err
}
func (r *Runtime) Refresh(id string) (project.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.active[id]; ok {
		return project.Session{}, errors.New("session busy")
	}
	return r.P.RefreshSource(id)
}
func (r *Runtime) loop() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	defer r.wg.Done()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-tick.C:
			if err := r.maintain(); err != nil {
				r.P.Emit("dispatch_error", "", "", err.Error())
			}
			continue
		case <-r.wake:
		}
		if e := r.dispatch(); e != nil {
			r.P.Emit("dispatch_error", "", "", e.Error())
		}
	}
}

type pendingTurn struct {
	preview           *livePreview
	id                int64
	handoff           string
	session, msg, key string
	profile           string
}

func (r *Runtime) dispatch() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.Options()
	if err != nil {
		return err
	}
	r.syncSchedule(o)
	// Defer automatic receipt review while paused, without blocking chat.
	rows, e := r.P.DB.Query(`SELECT t.id,t.session_id,t.message,coalesce(t.request_key,''),coalesce(m.profile,'')
 FROM turns t JOIN (
 SELECT coalesce(min(id) FILTER(WHERE session_id=? AND id>? AND
 (request_key LIKE 'user:%' OR request_key LIKE 'upload:%')),min(id)) id
 FROM turns WHERE status='queued'
 AND (? OR coalesce(request_key,'') NOT LIKE 'review:%')
 AND (? OR (id>? AND (request_key LIKE 'user:%' OR request_key LIKE 'upload:%')))
 GROUP BY session_id) q ON q.id=t.id
 LEFT JOIN session_models m ON m.session_id=t.session_id ORDER BY t.id`, r.P.Info.MainID, r.startupCursor, r.windowOpen, !r.managed || r.windowOpen, r.startupCursor)
	if e != nil {
		return e
	}
	var queue []pendingTurn
	for rows.Next() {
		var q pendingTurn
		if e = rows.Scan(&q.id, &q.session, &q.msg, &q.key, &q.profile); e != nil {
			rows.Close()
			return e
		}
		queue = append(queue, q)
	}
	if e = errors.Join(rows.Err(), rows.Close()); e != nil {
		return e
	}
	for _, q := range queue {
		if r.ctx.Err() != nil {
			return nil
		}
		if _, ok := r.active[q.session]; ok {
			continue
		}
		n := len(r.active)
		if _, ok := r.active[r.P.Info.MainID]; ok {
			n--
		}
		if q.session != r.P.Info.MainID && (!r.windowOpen || n >= r.Config.Limits.Parallel) {
			continue
		}
		s, err := r.P.Session(q.session)
		if err == nil && s.ChallengeID != "" {
			state, e := r.control(s.ChallengeID)
			if e != nil {
				return e
			}
			// Once a manual answer is delivered the research jobs are gated,
			// but follow-up messages (including requests from Writeup) still
			// belong to their recipient. Do not resume old work assignments.
			if state.Verdict == "DELIVERED" && (strings.HasPrefix(q.key, "user:") || strings.HasPrefix(q.key, "upload:") || strings.HasPrefix(q.msg, "[会话消息，来源 ")) && s.Role != "writeup" {
				state.Verdict = ""
			}
			if (!o.Writeups && s.Role == "writeup") || !r.available(s, state) {
				continue
			}
		}
		if err == nil && strings.HasPrefix(q.key, "intake:") {
			s, err = r.P.RefreshSource(s.ID)
		}
		if err != nil {
			if _, e := r.P.DB.Exec("UPDATE turns SET status='failed', result=?,finished_ms=? WHERE id=?", err.Error(), time.Now().UnixMilli(), q.id); e != nil {
				return e
			}
			r.P.Emit("session_error", "", q.session, err.Error())
			pulse(r.wake)
			continue
		}
		cfg, err := r.Config.WithSessionModel(s.Role, q.profile).Model(s.Role)
		if err != nil {
			// Preserve the message until configuration is supplied on reopen.
			r.mainEvent("needs_model", s, err.Error())
			continue
		}
		ctx := agent.WithModelObserver(r.ctx, r.tokenObserver(s, cfg))
		if s.ChallengeID != "" {
			if _, err = r.P.DB.Exec("INSERT OR REPLACE INTO turn_versions VALUES(?,?)", q.id, s.Version); err != nil {
				return err
			}
		}
		if _, err = r.P.DB.Exec("UPDATE turns SET status='running', started_ms=? WHERE id=?", time.Now().UnixMilli(), q.id); err != nil {
			return err
		}
		ctx, cancel := context.WithCancelCause(ctx)
		q.preview = &livePreview{id: q.id, started: time.Now().UnixMilli()}
		r.active[s.ID] = runningTurn{session: s, cancel: cancel, profile: q.profile, preview: q.preview}
		r.wg.Add(1)
		go r.execute(ctx, s, cfg, q)
	}
	return nil
}

func (r *Runtime) execute(ctx context.Context, s project.Session, cfg agent.Config, q pendingTurn) {
	defer r.wg.Done()
	role := r.Config.Agents[s.Role]
	ctx, cancel := context.WithTimeoutCause(ctx, time.Duration(role.Timeout)*time.Second, agent.AbortRunHardTimeout)
	defer cancel()
	r.mainEvent("started", s, s.Role)
	before, err := r.publication(s)
	var result string
	var attemptedPublication bool
	if err == nil {
		turn := agent.LocalTurn{
			ID: s.ID, Role: s.Role, WorkDir: s.WorkDir, TranscriptDir: s.TranscriptDir,
			Message: q.msg, Prompt: r.prompt(s) + "\n" + role.Instructions,
			MaxTurns: role.Turns, MaxDuration: time.Duration(role.Timeout) * time.Second,
			Noa: r.Config.Limits.Noa, Tools: r.tools(s), Inbox: r.turnInbox(s, q),
			CanWait:   func() bool { return r.hasActiveChild(s) },
			OnHandoff: func(detail string) { q.handoff = detail },
			Emit: func(kind, detail string) {
				q.preview.observe(kind, detail)
				if kind == "tool_use" && detail == "publish_writeup" {
					attemptedPublication = true
				}
				if kind == "usage" || kind == "tool_use" {
					r.mainEvent(kind, s, detail)
				}
			},
		}
		if agent.RequiresResearchMemory(s.Role) {
			origin, _, _ := strings.Cut(q.key, ":")
			switch origin {
			case "user", "upload":
				switch strings.ToLower(strings.Trim(strings.TrimSpace(q.msg), "。.!！ ")) {
				case "继续", "继续吧", "continue", "resume":
					turn.PreserveObjective = true
				default:
					turn.Prompt += "\n本轮是用户直接输入。仅在用户明确修正时更新原目标与验收条件。"
				}
			case "intake", "assignment", "command":
				turn.Prompt += "\n本轮是本版收题或上级委派，仅在项目原有范围内处理。"
			default:
				turn.PreserveObjective = true
			}
			if turn.PreserveObjective {
				turn.Prompt += "\n本轮是续接或内部消息，沿用已有目标。不要向 research_record 传 objective 或 completion_criteria。确认正式改派后以新记录为准。"
			}
		}
		result, err = r.runTurn(ctx, cfg, turn, s, q.key, q.profile)
	}
	status := "completed"
	if err != nil {
		status = "failed"
		result = err.Error()
		var incomplete *agent.ResearchIncompleteError
		if errors.As(err, &incomplete) {
			status = incomplete.Status
			if status == "waiting" {
				result = incomplete.Detail
			}
		} else if errors.Is(err, agent.ErrIncompleteRun) {
			status = "interrupted"
		}
	}
	r.mu.Lock()
	defer func() {
		r.active[s.ID].cancel(nil)
		delete(r.active, s.ID)
		r.mu.Unlock()
		pulse(r.wake)
	}()
	if ctx.Err() != nil {
		status = "cancelled"
		result = "本轮已停止。"
		if r.ctx.Err() != nil {
			status = "interrupted"
			result = "项目已关闭，本轮中断。未重放原请求。"
		} else if errors.Is(context.Cause(ctx), agent.AbortPausedByUser) {
			status = "paused"
			result = "项目或本题已暂停。"
		} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			status = "timed_out"
			result = "本轮达到会话时间上限。"
		} else if st, e := r.control(s.ChallengeID); e == nil {
			switch st.Reason {
			case "complete":
				result = "本题已通过，结束本轮。"
			case "stopped":
				result = "本题已停止。"
			}
		}
	}
	if s.Role == "writeup" && ctx.Err() == nil {
		after, e := r.publication(s)
		switch {
		case e != nil:
			status, result = "failed", e.Error()
		case after != "" && after != before:
			status, result = "completed", "报告已发布。"
		case status == "completed" && attemptedPublication:
			status, result = "failed", "未找到本轮有效发布记录，请核对候选、材料版本和发布错误。"
		case status == "completed":
			status, result = "unpublished", "报告未发布。请补充依据或让 Main 通知本会话修订。"
		}
	}
	if cfg.APIKey != "" {
		q.handoff = strings.ReplaceAll(q.handoff, cfg.APIKey, "[redacted]")
		result = strings.ReplaceAll(result, cfg.APIKey, "[redacted]")
	}
	if _, e := r.P.DB.Exec("UPDATE turns SET status=?,result=?,finished_ms=? WHERE id=?", status, result, time.Now().UnixMilli(), q.id); e != nil {
		r.mainEvent("storage_error", s, e.Error())
		return
	}
	r.mainEvent(status, s, result)
	if err := r.finished(s, q, status, result); err != nil {
		r.mainEvent("dispatch_error", s, err.Error())
	}
}

func marshal(v any) string { b, _ := json.Marshal(v); return string(b) }
