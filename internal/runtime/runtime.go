// Package runtime coordinates local projects. The CLI and TUI use the same
// queue and durable event stream. A main turn never owns challenge cancellation.
package runtime

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/settings"
)

type Runner func(context.Context, agent.Config, agent.LocalTurn) (string, error)
type Runtime struct {
	P       *project.Project
	Config  settings.Config
	run     Runner
	ctx     context.Context
	cancel  context.CancelCauseFunc
	mu      sync.Mutex
	usageMu sync.Mutex
	// One writer per Session, even if new messages arrive during a tool call.
	active        map[string]runningTurn
	jobs          map[string]*shellTask
	wake          chan struct{}
	network       chan struct{}
	wg            sync.WaitGroup
	paused        bool
	managed       bool
	startupCursor int64
	windowOpen    bool
	windowCtx     context.Context
	endWindow     context.CancelFunc
	hold          bool // explicit pause also holds fresh Main input; cold start accepts new messages
	retrySleep    func(context.Context, time.Duration) error
}

type runningTurn struct {
	preview *livePreview
	session project.Session
	cancel  context.CancelCauseFunc
	profile string
}

const tables = inboxSchema + `
CREATE TABLE IF NOT EXISTS challenge_control(challenge_id TEXT PRIMARY KEY REFERENCES challenges(id),paused INTEGER NOT NULL DEFAULT 0,reason TEXT NOT NULL DEFAULT '',detail TEXT NOT NULL DEFAULT '',solvers INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS options(id INTEGER PRIMARY KEY CHECK(id=1),paused INTEGER NOT NULL DEFAULT 0,server TEXT NOT NULL DEFAULT '',start_ms INTEGER NOT NULL DEFAULT 0,end_ms INTEGER NOT NULL DEFAULT 0,writeups INTEGER NOT NULL DEFAULT 1,zone TEXT NOT NULL DEFAULT 'Asia/Shanghai',web_search INTEGER NOT NULL DEFAULT 0);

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
CREATE TABLE IF NOT EXISTS observations(
 ref TEXT PRIMARY KEY,server TEXT NOT NULL,method TEXT NOT NULL,
 args TEXT NOT NULL,text TEXT NOT NULL,bytes INTEGER NOT NULL,created_ms INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS observations_recent ON observations(created_ms DESC);
CREATE TABLE IF NOT EXISTS submission_bindings(
 server TEXT PRIMARY KEY,method TEXT NOT NULL,flag_path TEXT NOT NULL,
 challenge_path TEXT NOT NULL DEFAULT '',constants TEXT NOT NULL DEFAULT '{}',
 verdict_path TEXT NOT NULL DEFAULT '',accepted_values TEXT NOT NULL DEFAULT '[]',
 rejected_values TEXT NOT NULL DEFAULT '[]',updated_ms INTEGER NOT NULL);
` + activitySchema + materialSchema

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
	// Never inherit an old run switch after a service restart.
	if managed {
		if _, e := p.DB.Exec("UPDATE options SET paused=1"); e != nil {
			return nil, e
		}
	} else if p.Info.Mode == "auto" {
		if _, e := p.DB.Exec("UPDATE options SET paused=1 WHERE start_ms=0 AND end_ms=0"); e != nil {
			return nil, e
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
	r.windowCtx, r.endWindow = context.WithCancel(ctx)
	r.endWindow()
	if managed {
		if e := p.DB.QueryRow("SELECT coalesce(max(id),0) FROM turns").Scan(&r.startupCursor); e != nil {
			cancel(e)
			return nil, e
		}
	}

	if err := r.recoverInputs(); err != nil {
		cancel(err)
		return nil, err
	}
	initial, err := r.Options()
	if err != nil {
		cancel(err)
		return nil, err
	}
	r.syncSchedule(initial)
	if err := r.recoverMaterialBatches(); err != nil {
		cancel(err)
		return nil, err
	}
	r.wg.Add(2)
	go r.loop()
	go r.exchange()
	r.signal()
	return r, nil
}
func (r *Runtime) Close() {
	r.cancel(agent.AbortShutdown)
	r.wg.Wait()
	runtimeSubmissionSessions.closePrefix(r.P.Info.ID + ":")
}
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

func marshal(v any) string { b, _ := json.Marshal(v); return string(b) }

func (r *Runtime) Busy() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.active) > 0
}
func (r *Runtime) Held() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hold
}
