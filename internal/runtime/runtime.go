// Package runtime coordinates local projects. The CLI and TUI use the same
// queue and durable event stream. A main turn never owns challenge cancellation.
package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"golang.org/x/sync/singleflight"
)

type Runner func(context.Context, agent.Config, agent.LocalTurn) (string, error)
type Runtime struct {
	P          *project.Project
	Config     settings.Config
	run        Runner
	ctx        context.Context
	cancel     context.CancelCauseFunc
	mu         sync.Mutex
	usageMu    sync.Mutex
	webFetches singleflight.Group
	// One writer per Session, even if new messages arrive during a tool call.
	active              map[string]runningTurn
	jobs                map[string]*shellTask
	idleMCP             map[string]*idleExtensions
	wake                chan struct{}
	network             chan struct{}
	eventWake           chan struct{}
	wg                  sync.WaitGroup
	paused              bool
	managed             bool
	startupCursor       int64
	windowOpen          bool
	windowCtx           context.Context
	endWindow           context.CancelFunc
	hold                bool // explicit pause also holds fresh Main input; cold start accepts new messages
	retrySleep          func(context.Context, time.Duration) error
	autoGate            AutoAdmissionGate
	hintMu              sync.Mutex
	confirmMu           sync.Mutex
	pendingSched        pendingScheduleConfirmation
	pendingHelperGrants map[string]pendingHelperGrant
}

type runningTurn struct {
	preview *livePreview
	session project.Session
	cancel  context.CancelCauseFunc
	profile string
}

const tables = inboxSchema + `
CREATE TABLE IF NOT EXISTS challenge_control(challenge_id TEXT PRIMARY KEY REFERENCES challenges(id),paused INTEGER NOT NULL DEFAULT 0,reason TEXT NOT NULL DEFAULT '',detail TEXT NOT NULL DEFAULT '',solvers INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS options(id INTEGER PRIMARY KEY CHECK(id=1),paused INTEGER NOT NULL DEFAULT 0,server TEXT NOT NULL DEFAULT '',start_ms INTEGER NOT NULL DEFAULT 0,end_ms INTEGER NOT NULL DEFAULT 0,writeups INTEGER NOT NULL DEFAULT 1,zone TEXT NOT NULL DEFAULT 'Asia/Shanghai',web_search INTEGER NOT NULL DEFAULT 0,manual_start INTEGER NOT NULL DEFAULT 0,gpt_helper INTEGER NOT NULL DEFAULT 1,gemini_helper INTEGER NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS platform_sync(
 server TEXT PRIMARY KEY,
 cursor TEXT NOT NULL DEFAULT '',
 last_event_ms INTEGER NOT NULL DEFAULT 0,
 last_error TEXT NOT NULL DEFAULT '',
 updated_ms INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS platform_events(
 server TEXT NOT NULL,
 event_id TEXT NOT NULL,
 type TEXT NOT NULL,
 route TEXT NOT NULL,
 challenge_external_id TEXT NOT NULL DEFAULT '',
 occurred_ms INTEGER NOT NULL,
 ingested_ms INTEGER NOT NULL,
 enqueued_ms INTEGER NOT NULL DEFAULT 0,
 delivered_ms INTEGER NOT NULL DEFAULT 0,
 processed_ms INTEGER NOT NULL DEFAULT 0,
 turn_id INTEGER NOT NULL DEFAULT 0,
 payload TEXT NOT NULL,
 PRIMARY KEY(server,event_id));
CREATE INDEX IF NOT EXISTS platform_events_route ON platform_events(server,route,processed_ms,ingested_ms);
CREATE INDEX IF NOT EXISTS platform_events_delivery ON platform_events(server,route,turn_id,ingested_ms);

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
CREATE UNIQUE INDEX IF NOT EXISTS one_helper_session ON sessions(challenge_id,role)
 WHERE role IN ('gpt_helper','gemini_helper') AND challenge_id IS NOT NULL;
CREATE TABLE IF NOT EXISTS helper_calls(
 id TEXT PRIMARY KEY,
 helper_role TEXT NOT NULL,
 challenge_id TEXT NOT NULL REFERENCES challenges(id),
 caller_session_id TEXT NOT NULL REFERENCES sessions(id),
 caller_role TEXT NOT NULL,
 helper_session_id TEXT NOT NULL REFERENCES sessions(id),
 request_version INTEGER NOT NULL,
 turn_id INTEGER UNIQUE REFERENCES turns(id),
 status TEXT NOT NULL,
 charged INTEGER NOT NULL DEFAULT 1,
 created_ms INTEGER NOT NULL,
 started_ms INTEGER,
 finished_ms INTEGER,
 error TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS helper_calls_caller ON helper_calls(caller_session_id,helper_role,charged);
CREATE INDEX IF NOT EXISTS helper_calls_helper ON helper_calls(helper_session_id,status);
CREATE TABLE IF NOT EXISTS helper_grants(
 id INTEGER PRIMARY KEY,
 caller_session_id TEXT NOT NULL REFERENCES sessions(id),
 helper_role TEXT NOT NULL,
 extra_calls INTEGER NOT NULL CHECK(extra_calls>0),
 created_ms INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS helper_grants_caller ON helper_grants(caller_session_id,helper_role);
CREATE TABLE IF NOT EXISTS helper_limit_requests(
 id TEXT PRIMARY KEY,
 helper_role TEXT NOT NULL,
 challenge_id TEXT NOT NULL REFERENCES challenges(id),
 caller_session_id TEXT NOT NULL REFERENCES sessions(id),
 caller_role TEXT NOT NULL,
 request_version INTEGER NOT NULL,
 message TEXT NOT NULL,
 status TEXT NOT NULL,
 created_ms INTEGER NOT NULL,
 resolved_ms INTEGER,
 granted_call_id TEXT NOT NULL DEFAULT '');
CREATE UNIQUE INDEX IF NOT EXISTS one_open_helper_limit
 ON helper_limit_requests(caller_session_id,helper_role)
 WHERE status IN ('waiting','confirming');
CREATE TABLE IF NOT EXISTS observations(
 ref TEXT PRIMARY KEY,server TEXT NOT NULL,method TEXT NOT NULL,
 args TEXT NOT NULL,text TEXT NOT NULL,bytes INTEGER NOT NULL,created_ms INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS observations_recent ON observations(created_ms DESC);
CREATE TABLE IF NOT EXISTS submission_bindings(
 server TEXT PRIMARY KEY,method TEXT NOT NULL,flag_path TEXT NOT NULL,
 challenge_path TEXT NOT NULL DEFAULT '',constants TEXT NOT NULL DEFAULT '{}',
 verdict_path TEXT NOT NULL DEFAULT '',accepted_values TEXT NOT NULL DEFAULT '[]',
 rejected_values TEXT NOT NULL DEFAULT '[]',updated_ms INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS hint_bindings(
 server TEXT PRIMARY KEY,method TEXT NOT NULL,challenge_path TEXT NOT NULL,
 constants TEXT NOT NULL DEFAULT '{}',updated_ms INTEGER NOT NULL);
` + activitySchema + materialSchema

func Open(parent context.Context, p *project.Project, c settings.Config, run Runner) (*Runtime, error) {
	return openRuntime(parent, p, c, run, false)
}

// OpenPaused is the service cold-start path. Manual projects are disarmed
// before workers see saved queue; automatic projects preserve their explicit
// time-window/manual-override state across service restarts.
func OpenPaused(parent context.Context, p *project.Project, c settings.Config, run Runner) (*Runtime, error) {
	return openRuntime(parent, p, c, run, true)
}

func openRuntime(parent context.Context, p *project.Project, c settings.Config, run Runner, managed bool) (*Runtime, error) {
	if _, e := p.DB.Exec(tables); e != nil {
		return nil, e
	}
	if e := p.EnsureFlagProgress(); e != nil {
		return nil, e
	}
	if _, e := p.DB.Exec(collabSchema); e != nil {
		return nil, e
	}
	if err := ensureTurnPriority(p.DB); err != nil {
		return nil, err
	}
	if err := ensureOptionsManualStart(p.DB); err != nil {
		return nil, err
	}
	if err := ensureOptionsHelpers(p.DB); err != nil {
		return nil, err
	}
	if _, e := p.DB.Exec("INSERT OR IGNORE INTO options(id,writeups) VALUES(1,?)", p.Info.Mode == "manual"); e != nil {
		return nil, e
	}
	// Manual projects never inherit an old run switch. Automatic projects use
	// the persisted time window and manual override as their run state.
	if managed && p.Info.Mode == "manual" {
		if _, e := p.DB.Exec("UPDATE options SET paused=1,manual_start=0"); e != nil {
			return nil, e
		}
	} else if p.Info.Mode == "auto" {
		if _, e := p.DB.Exec("UPDATE options SET paused=1,manual_start=0 WHERE start_ms=0 AND end_ms=0"); e != nil {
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
	r := &Runtime{P: p, Config: c, run: run, ctx: ctx, cancel: cancel, paused: paused, active: map[string]runningTurn{}, wake: make(chan struct{}, 1), network: make(chan struct{}, 1), eventWake: make(chan struct{}, 1)}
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
	if err := r.ensurePlatformBindings(initial.Server); err != nil {
		cancel(err)
		return nil, err
	}
	r.syncSchedule(initial)
	if err := r.recoverMaterialBatches(); err != nil {
		cancel(err)
		return nil, err
	}
	r.wg.Add(3)
	go r.loop()
	go r.exchange()
	go r.platformEventsLoop()
	r.signal()
	return r, nil
}

// Older project databases predate the manual early-start override. Add the
// column in place so they keep their configured schedule and paused state.
func ensureOptionsManualStart(db *sql.DB) error {
	rows, err := db.Query("PRAGMA table_info(options)")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var fallback any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &fallback, &primary); err != nil {
			rows.Close()
			return err
		}
		if name == "manual_start" {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err = db.Exec("ALTER TABLE options ADD COLUMN manual_start INTEGER NOT NULL DEFAULT 0")
	return err
}

func ensureOptionsHelpers(db *sql.DB) error {
	rows, err := db.Query("PRAGMA table_info(options)")
	if err != nil {
		return err
	}
	foundGPT, foundGemini := false, false
	for rows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var fallback any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &fallback, &primary); err != nil {
			rows.Close()
			return err
		}
		foundGPT = foundGPT || name == "gpt_helper"
		foundGemini = foundGemini || name == "gemini_helper"
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !foundGPT {
		if _, err := db.Exec("ALTER TABLE options ADD COLUMN gpt_helper INTEGER NOT NULL DEFAULT 1"); err != nil {
			return err
		}
	}
	if !foundGemini {
		if _, err := db.Exec("ALTER TABLE options ADD COLUMN gemini_helper INTEGER NOT NULL DEFAULT 1"); err != nil {
			return err
		}
	}
	return nil
}
func (r *Runtime) Close() {
	r.cancel(agent.AbortShutdown)
	r.mu.Lock()
	r.stopIdleMCP("", "")
	r.mu.Unlock()
	r.wg.Wait()
	r.clearProjectScratch()
	runtimePlatformSessions.closePrefix(r.P.Info.ID + ":")
}
func pulse(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}
func (r *Runtime) signal() { pulse(r.wake); pulse(r.network); pulse(r.eventWake) }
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
