// Package runtime coordinates local projects. The CLI and TUI use the same
// queue and durable event stream. A main turn never owns challenge cancellation.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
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
	watchCancel    context.CancelFunc
	watchWake      chan struct{}
	syncErrors     map[string]string
}

type runningTurn struct {
	preview *livePreview
	digest  bool
	session project.Session
	cancel  context.CancelCauseFunc
	profile string
}

const tables = watchSchema + inboxSchema + `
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
` + activitySchema + draftSchema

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
	if p.Info.Mode == "auto" {
		r.watchWake = make(chan struct{}, 1)
		r.wg.Add(1)
		go r.watchLoop()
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

func (r *Runtime) execute(ctx context.Context, s project.Session, cfg agent.Config, q pendingTurn) {
	defer r.wg.Done()
	role := r.Config.Agents[s.Role]
	ctx, cancel := context.WithTimeoutCause(ctx, time.Duration(role.Timeout)*time.Second, agent.AbortRunHardTimeout)
	defer cancel()
	r.mainEvent("started", s, s.Role)
	before, err := r.publication(s)
	var result string
	var attemptedPublication bool
	recordTool := func(a agent.ToolActivity) {
		if a.Status == "running" && a.Name == "publish_writeup" {
			attemptedPublication = true
		}
		if err := r.recordTool(s, q.preview, a); err != nil {
			r.mainEvent("storage_error", s, "工具活动保存失败")
		}
	}
	if err == nil {
		turn := agent.LocalTurn{
			ID: s.ID, Role: s.Role, WorkDir: s.WorkDir, TranscriptDir: s.TranscriptDir,
			Message: q.msg, Prompt: r.prompt(s) + "\n" + role.Instructions,
			MaxTurns: role.Turns, MaxDuration: time.Duration(role.Timeout) * time.Second,
			Noa: r.Config.Limits.Noa, Tools: r.tools(s), Inbox: r.turnInbox(s, q),
			CanWait:   func() bool { return r.hasActiveChild(s) },
			OnHandoff: func(detail string) { q.handoff = detail },
			OnTool:    recordTool,
			Emit: func(kind, detail string) {
				switch kind {
				case "visible_delta":
					q.preview.observe(kind, detail)
				case "tool_use":
					recordTool(agent.ToolActivity{Name: detail, Status: "running"})
				case "tool_result":
					recordTool(agent.ToolActivity{Name: detail, Status: "completed"})
				case "usage":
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
		if s.Role == "main" && strings.HasPrefix(q.key, "watch:") {
			result, err = r.digestTurn(ctx, cfg, turn)
		} else {
			result, err = r.runTurn(ctx, cfg, turn, s, q.key, q.profile)
		}
	}
	if err := r.finishTools(q.preview); err != nil {
		r.mainEvent("storage_error", s, "未完成的工具状态保存失败")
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
