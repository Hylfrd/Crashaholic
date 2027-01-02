// Package runtime coordinates local projects. The CLI and TUI use the same
// queue and durable event stream. A main turn never owns challenge cancellation.
package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/dbschema"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	vpnmanager "github.com/Hylfrd/Crashaholic/internal/vpn"
	"golang.org/x/sync/singleflight"
)

type Runner func(context.Context, agent.Config, agent.LocalTurn) (string, error)

// Application is the mode-specific control plane attached to the shared
// execution engine. The engine itself never selects Manual or Auto behaviour;
// concrete runtimes in internal/manual and internal/auto provide it.
type Application interface {
	Mode() string
}

// ApplicationFactory receives the newly constructed engine so a mode runtime
// can keep the engine private while implementing the narrow controller
// interfaces the engine consumes.
type ApplicationFactory func(*Engine) Application

type Engine struct {
	P          *project.Project
	Config     settings.Config
	vpn        *vpnmanager.Manager
	run        Runner
	app        Application
	ctx        context.Context
	cancel     context.CancelCauseFunc
	mu         sync.Mutex
	usageMu    sync.Mutex
	routeMu    sync.Mutex
	webFetches singleflight.Group
	// One writer per Session, even if new messages arrive during a tool call.
	active              map[string]runningTurn
	jobs                map[string]*shellTask
	idleMCP             map[string]*idleExtensions
	wake                chan struct{}
	network             chan struct{}
	eventWake           chan struct{}
	platformWake        chan struct{}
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
	accessMu            sync.Mutex
	pendingAccess       *pendingAccessChange
	healthInterval      time.Duration
	modelProbe          func(context.Context, agent.Config) error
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
CREATE TABLE IF NOT EXISTS platform_profiles(
 server TEXT PRIMARY KEY,
 profile TEXT NOT NULL,
 digest TEXT NOT NULL,
 updated_ms INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS project_adapters(
 id TEXT NOT NULL,
 digest TEXT NOT NULL,
 manifest TEXT NOT NULL,
 directory TEXT NOT NULL,
 active INTEGER NOT NULL DEFAULT 0,
 created_ms INTEGER NOT NULL,
 activated_ms INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(id,digest));
CREATE UNIQUE INDEX IF NOT EXISTS one_active_project_adapter
 ON project_adapters(id) WHERE active=1;
CREATE TABLE IF NOT EXISTS platform_sources(
 server TEXT PRIMARY KEY,
 method TEXT NOT NULL,
 arguments TEXT NOT NULL DEFAULT '{}',
 items_path TEXT NOT NULL DEFAULT '',
 id_path TEXT NOT NULL,
 name_path TEXT NOT NULL DEFAULT '',
 difficulty_path TEXT NOT NULL DEFAULT '',
 hidden_path TEXT NOT NULL DEFAULT '',
 next_path TEXT NOT NULL DEFAULT '',
 cursor_argument TEXT NOT NULL DEFAULT '',
 updated_ms INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS platform_snapshot_seen(
 server TEXT NOT NULL,
 external_id TEXT NOT NULL,
 digest TEXT NOT NULL,
 hidden INTEGER NOT NULL DEFAULT 0,
 updated_ms INTEGER NOT NULL,
 PRIMARY KEY(server,external_id));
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
 started_ms INTEGER, finished_ms INTEGER, request_key TEXT UNIQUE, priority INTEGER NOT NULL DEFAULT 0);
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
 rejected_values TEXT NOT NULL DEFAULT '[]',duplicate_values TEXT NOT NULL DEFAULT '[]',updated_ms INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS hint_bindings(
 server TEXT PRIMARY KEY,method TEXT NOT NULL,challenge_path TEXT NOT NULL,
 constants TEXT NOT NULL DEFAULT '{}',cost_type TEXT NOT NULL DEFAULT 'unknown',
 cost_value INTEGER NOT NULL DEFAULT 0,cost_scope TEXT NOT NULL DEFAULT '',
 cost_note TEXT NOT NULL DEFAULT '',updated_ms INTEGER NOT NULL);
` + activitySchema + materialSchema + modelRouteSchema

func Open(parent context.Context, p *project.Project, c settings.Config, run Runner) (*Engine, error) {
	return openRuntime(parent, p, c, run, false, nil)
}

// OpenPaused is the service cold-start path. Manual projects are disarmed
// before workers see saved queue; automatic projects preserve their explicit
// time-window/manual-override state across service restarts.
func OpenPaused(parent context.Context, p *project.Project, c settings.Config, run Runner) (*Engine, error) {
	return openRuntime(parent, p, c, run, true, nil)
}

// OpenWithApplication opens the shared engine for a concrete mode runtime.
func OpenWithApplication(parent context.Context, p *project.Project, c settings.Config, run Runner, application ApplicationFactory) (*Engine, error) {
	return openRuntime(parent, p, c, run, false, application)
}

// OpenPausedWithApplication is the service cold-start path for a concrete
// mode runtime.
func OpenPausedWithApplication(parent context.Context, p *project.Project, c settings.Config, run Runner, application ApplicationFactory) (*Engine, error) {
	return openRuntime(parent, p, c, run, true, application)
}

func openRuntime(parent context.Context, p *project.Project, c settings.Config, run Runner, managed bool, application ApplicationFactory) (*Engine, error) {
	if _, e := p.DB.Exec(tables); e != nil {
		return nil, e
	}
	if e := p.EnsureFlagProgress(); e != nil {
		return nil, e
	}
	if _, e := p.DB.Exec(collabSchema); e != nil {
		return nil, e
	}
	if err := dbschema.EnsureColumns(p.DB, "environment_policy",
		dbschema.Column{Name: "first_round_ms", Definition: "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return nil, err
	}
	if err := dbschema.EnsureColumns(p.DB, "environment_leases",
		dbschema.Column{Name: "round", Definition: "INTEGER NOT NULL DEFAULT 0"},
		dbschema.Column{Name: "budget_ms", Definition: "INTEGER NOT NULL DEFAULT 0"},
		dbschema.Column{Name: "extension_ms", Definition: "INTEGER NOT NULL DEFAULT 0"},
		dbschema.Column{Name: "lease_ready", Definition: "INTEGER NOT NULL DEFAULT 0"},
		dbschema.Column{Name: "checkpoint_ms", Definition: "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return nil, err
	}
	if err := dbschema.EnsureColumns(p.DB, "turns", dbschema.Column{Name: "priority", Definition: "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return nil, err
	}
	if err := ensureOptionsColumns(p.DB); err != nil {
		return nil, err
	}
	if err := dbschema.EnsureColumns(p.DB, "challenge_environment",
		dbschema.Column{Name: "ready", Definition: "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return nil, err
	}
	if err := dbschema.EnsureColumns(p.DB, "hint_bindings",
		dbschema.Column{Name: "cost_type", Definition: "TEXT NOT NULL DEFAULT 'unknown'"},
		dbschema.Column{Name: "cost_value", Definition: "INTEGER NOT NULL DEFAULT 0"},
		dbschema.Column{Name: "cost_scope", Definition: "TEXT NOT NULL DEFAULT ''"},
		dbschema.Column{Name: "cost_note", Definition: "TEXT NOT NULL DEFAULT ''"}); err != nil {
		return nil, err
	}
	if err := dbschema.EnsureColumns(p.DB, "submission_bindings",
		dbschema.Column{Name: "duplicate_values", Definition: "TEXT NOT NULL DEFAULT '[]'"}); err != nil {
		return nil, err
	}
	// Older projects received an unconfigured implicit single-slot policy.
	// Rows never explicitly updated keep updated_ms=0 so they can be reset once
	// to the generic "unconfigured" state instead of baking in a mode default.
	if _, err := p.DB.Exec(`UPDATE environment_policy
 SET max_environments=0,lease_ms=0 WHERE id=1 AND updated_ms=0 AND max_environments=1 AND lease_ms=1200000`); err != nil {
		return nil, err
	}
	if err := initTokenUsage(p.DB); err != nil {
		return nil, err
	}
	if run == nil {
		run = agent.RunLocal
	}
	ctx, cancel := context.WithCancelCause(parent)
	r := &Engine{P: p, Config: c, vpn: vpnmanager.Open(p.Dir), run: run, ctx: ctx, cancel: cancel, active: map[string]runningTurn{}, wake: make(chan struct{}, 1), network: make(chan struct{}, 1), eventWake: make(chan struct{}, 1), platformWake: make(chan struct{}, 1)}
	if err := r.initializeModelRoutes(); err != nil {
		cancel(err)
		return nil, err
	}
	if application != nil {
		r.app = application(r)
		if r.app == nil {
			cancel(errors.New("project runtime returned no application controller"))
			return nil, errors.New("project runtime returned no application controller")
		}
	}
	defaultWriteups := p.Info.Mode == "manual"
	startup, controlledStartup := r.startupController()
	if controlledStartup {
		defaultWriteups = startup.DefaultWriteups()
	}
	if _, e := p.DB.Exec("INSERT OR IGNORE INTO options(id,writeups) VALUES(1,?)", defaultWriteups); e != nil {
		cancel(e)
		return nil, e
	}
	if controlledStartup {
		if e := startup.PrepareOpen(r, managed); e != nil {
			cancel(e)
			return nil, e
		}
	} else if managed && p.Info.Mode == "manual" {
		if _, e := p.DB.Exec("UPDATE options SET paused=1,manual_start=0"); e != nil {
			cancel(e)
			return nil, e
		}
	} else if p.Info.Mode == "auto" {
		if _, e := p.DB.Exec("UPDATE options SET paused=1,manual_start=0 WHERE start_ms=0 AND end_ms=0"); e != nil {
			cancel(e)
			return nil, e
		}
	}
	if err := p.DB.QueryRow("SELECT paused FROM options").Scan(&r.paused); err != nil {
		cancel(err)
		return nil, err
	}
	if r.paused {
		if err := p.CleanupPausedQueuedTurns(); err != nil {
			cancel(err)
			return nil, err
		}
	}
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
	r.wg.Add(4)
	go r.loop()
	go r.exchange()
	go r.platformEventsLoop()
	go r.modelHealthLoop()
	r.signal()
	return r, nil
}

func ensureOptionsColumns(db *sql.DB) error {
	return dbschema.EnsureColumns(db, "options",
		dbschema.Column{Name: "manual_start", Definition: "INTEGER NOT NULL DEFAULT 0"},
		dbschema.Column{Name: "gpt_helper", Definition: "INTEGER NOT NULL DEFAULT 1"},
		dbschema.Column{Name: "gemini_helper", Definition: "INTEGER NOT NULL DEFAULT 1"},
	)
}
func (r *Engine) Close() {
	r.cancel(agent.AbortShutdown)
	r.mu.Lock()
	r.stopIdleMCP("", "")
	r.mu.Unlock()
	r.wg.Wait()
	if r.vpn != nil {
		_ = r.vpn.Close()
	}
	r.clearProjectScratch()
	runtimePlatformSessions.closePrefix(r.P.Info.ID + ":")
}
func pulse(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}
func (r *Engine) signal() { pulse(r.wake); pulse(r.network); pulse(r.eventWake) }
func (r *Engine) mainEvent(kind string, s project.Session, detail string) error {
	return r.P.Emit(kind, s.ChallengeID, s.ID, detail)
}

func marshal(v any) string { b, _ := json.Marshal(v); return string(b) }

func (r *Engine) Busy() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.active) > 0
}
func (r *Engine) Held() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hold
}
