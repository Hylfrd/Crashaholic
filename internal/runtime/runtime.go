// Package runtime coordinates local projects. The CLI and future TUI use the same
// queue and durable event stream. A main turn never owns challenge cancellation.
package runtime

import (
	"context"
	"database/sql"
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
	P      *project.Project
	Config settings.Config
	run    Runner
	ctx    context.Context
	cancel context.CancelCauseFunc
	mu     sync.Mutex
	// One writer per Session, even if new messages arrive during a tool call.
	active  map[string]context.CancelCauseFunc
	budgets map[string]*agent.RunBudget
	wake    chan struct{}
	network chan struct{}
	wg      sync.WaitGroup
	paused  bool
}

const tables = `
CREATE TABLE IF NOT EXISTS options(id INTEGER PRIMARY KEY CHECK(id=1),paused INTEGER NOT NULL DEFAULT 0,server TEXT NOT NULL DEFAULT '',start_ms INTEGER NOT NULL DEFAULT 0,end_ms INTEGER NOT NULL DEFAULT 0,writeups INTEGER NOT NULL DEFAULT 1,discovery TEXT NOT NULL DEFAULT '');
INSERT OR IGNORE INTO options(id) VALUES(1);
CREATE TABLE IF NOT EXISTS turns(
 id INTEGER PRIMARY KEY,session_id TEXT NOT NULL REFERENCES sessions(id), message TEXT NOT NULL,
 status TEXT NOT NULL DEFAULT 'queued', result TEXT NOT NULL DEFAULT '', queued_ms INTEGER NOT NULL,
 started_ms INTEGER, finished_ms INTEGER, request_key TEXT UNIQUE);
CREATE INDEX IF NOT EXISTS pending ON turns(status,id);
UPDATE turns SET status='interrupted',finished_ms=unixepoch()*1000 WHERE status='running';
CREATE TABLE IF NOT EXISTS usage(challenge_id TEXT PRIMARY KEY, calls INTEGER NOT NULL);
`

func Open(parent context.Context, p *project.Project, c settings.Config, run Runner) (*Runtime, error) {
	if _, e := p.DB.Exec(tables); e != nil {
		return nil, e
	}
	var paused bool
	if err := p.DB.QueryRow("SELECT paused FROM options").Scan(&paused); err != nil {
		return nil, err
	}
	if run == nil {
		run = agent.RunLocal
	}
	ctx, cancel := context.WithCancelCause(parent)
	r := &Runtime{P: p, Config: c, run: run, ctx: ctx, cancel: cancel, paused: paused, active: map[string]context.CancelCauseFunc{}, budgets: map[string]*agent.RunBudget{}, wake: make(chan struct{}, 1), network: make(chan struct{}, 1)}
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
	if r.P.Info.Mode == "auto" && !r.live(in.Source) {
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
		// Newer snapshots supersede unstarted intake, not running sessions.
		if _, err = r.P.DB.Exec("UPDATE turns SET status='superseded',finished_ms=? WHERE session_id=? AND status='queued' AND request_key LIKE 'intake:%'", time.Now().UnixMilli(), s.ID); err != nil {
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

func (r *Runtime) enqueue(s project.Session, msg, key string) (int64, error) {
	if strings.TrimSpace(msg) == "" || len(msg) > 1<<20 {
		return 0, errors.New("empty or oversized message")
	}
	if r.ctx.Err() != nil {
		return 0, r.ctx.Err()
	}
	res, err := r.P.DB.Exec("INSERT INTO turns(session_id,message,queued_ms,request_key) VALUES(?,?,?,NULLIF(?,'')) ON CONFLICT(request_key) DO NOTHING", s.ID, msg, time.Now().UnixMilli(), key)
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
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, e := r.P.DB.Exec("UPDATE options SET paused=?", pause); e != nil {
		return e
	}
	r.paused = pause
	if pause {
		for id, c := range r.active {
			if id != r.P.Info.MainID {
				c(agent.AbortPausedByUser)
			}
		}
	}
	r.signal()
	return r.P.Emit("pause_changed", "", r.P.Info.MainID, fmt.Sprint(pause))
}
func (r *Runtime) Stop(id string) error {
	if id == "main" {
		id = r.P.Info.MainID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if f := r.active[id]; f != nil {
		f(agent.AbortChatStoppedByUser)
	}
	_, err := r.P.DB.Exec("UPDATE turns SET status='cancelled',finished_ms=? WHERE session_id=? AND status='queued'", time.Now().UnixMilli(), id)
	return err
}
func (r *Runtime) Refresh(id string) (project.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active[id] != nil {
		return project.Session{}, errors.New("session busy")
	}
	return r.P.RefreshSource(id)
}
func (r *Runtime) loop() {
	defer r.wg.Done()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.wake:
		}
		if e := r.dispatch(); e != nil {
			r.P.Emit("dispatch_error", "", "", e.Error())
		}
	}
}

type pendingTurn struct {
	id                int64
	session, msg, key string
}

func (r *Runtime) dispatch() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows, e := r.P.DB.Query("SELECT t.id,t.session_id,t.message,coalesce(t.request_key,'') FROM turns t JOIN (SELECT min(id) id FROM turns WHERE status='queued' GROUP BY session_id) q ON q.id=t.id ORDER BY t.id")
	if e != nil {
		return e
	}
	var queue []pendingTurn
	for rows.Next() {
		var q pendingTurn
		if e = rows.Scan(&q.id, &q.session, &q.msg, &q.key); e != nil {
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
		if r.active[q.session] != nil {
			continue
		}
		n := len(r.active)
		if r.active[r.P.Info.MainID] != nil {
			n--
		}
		if q.session != r.P.Info.MainID && (r.paused || n >= r.Config.Limits.Parallel) {
			continue
		}
		s, err := r.P.Session(q.session)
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
		cfg, err := r.Config.Model(s.Role)
		if err != nil {
			// Preserve the message until configuration is supplied on reopen.
			r.mainEvent("needs_model", s, err.Error())
			continue
		}
		var ctx context.Context = r.ctx
		if s.ChallengeID != "" {
			budget := r.budgets[s.ChallengeID]
			if budget == nil {
				budget, err = r.budget(s.ChallengeID)
				if err != nil {
					return err
				}
				r.budgets[s.ChallengeID] = budget
			}
			ctx = agent.WithRunBudget(ctx, budget)
		}
		if _, err = r.P.DB.Exec("UPDATE turns SET status='running', started_ms=? WHERE id=?", time.Now().UnixMilli(), q.id); err != nil {
			return err
		}
		ctx, cancel := context.WithCancelCause(ctx)
		r.active[s.ID] = cancel
		r.wg.Add(1)
		go r.execute(ctx, s, cfg, q)
	}
	return nil
}

func (r *Runtime) budget(id string) (*agent.RunBudget, error) {
	var base int64
	err := r.P.DB.QueryRow("SELECT calls FROM usage WHERE challenge_id=?", id).Scan(&base)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return &agent.RunBudget{Limit: r.Config.Limits.Calls - base, OnCall: func(n int64) {
		_, e := r.P.DB.Exec("INSERT INTO usage VALUES(?,?) ON CONFLICT(challenge_id) DO UPDATE SET calls=max(calls,excluded.calls)", id, base+n)
		if e != nil {
			r.P.Emit("budget_error", id, "", e.Error())
		}
	}}, nil
}

func (r *Runtime) execute(ctx context.Context, s project.Session, cfg agent.Config, q pendingTurn) {
	defer r.wg.Done()
	defer func() {
		r.mu.Lock()
		r.active[s.ID](nil)
		delete(r.active, s.ID)
		r.mu.Unlock()
		pulse(r.wake)
	}()
	role := r.Config.Agents[s.Role]
	ctx, cancel := context.WithTimeoutCause(ctx, time.Duration(role.Timeout)*time.Second, agent.AbortRunHardTimeout)
	defer cancel()
	r.mainEvent("started", s, s.Role)
	result, err := r.run(ctx, cfg, agent.LocalTurn{ID: s.ID, Role: s.Role, WorkDir: s.WorkDir, TranscriptDir: s.TranscriptDir, Message: q.msg, Prompt: r.prompt(s) + "\n" + role.Instructions, MaxTurns: role.Turns, MaxDuration: time.Duration(role.Timeout) * time.Second, Noa: r.Config.Limits.Noa, Tools: r.tools(s), Emit: func(kind, detail string) {
		if kind == "usage" || kind == "tool_use" {
			r.mainEvent(kind, s, detail)
		}
	}})
	status := "completed"
	if err != nil {
		status = "failed"
		result = err.Error()
		var incomplete *agent.ResearchIncompleteError
		if errors.As(err, &incomplete) {
			status = incomplete.Status
		}
	}
	if ctx.Err() != nil {
		status = "cancelled"
		if r.ctx.Err() != nil {
			status = "interrupted"
		} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			status = "timed_out"
		}
	}
	if cfg.APIKey != "" {
		result = strings.ReplaceAll(result, cfg.APIKey, "[redacted]")
	}
	if _, e := r.P.DB.Exec("UPDATE turns SET status=?,result=?,finished_ms=? WHERE id=?", status, result, time.Now().UnixMilli(), q.id); e != nil {
		r.mainEvent("storage_error", s, e.Error())
		return
	}
	r.mainEvent(status, s, result)
}

func marshal(v any) string { b, _ := json.Marshal(v); return string(b) }
