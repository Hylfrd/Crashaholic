package runtime

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/google/uuid"
)

const (
	ReasonWaitingEnvironment = "waiting_environment"
	ReasonDeferredQueueIdle  = "deferred_queue_idle"
	ReasonDeferredExplicit   = "deferred_explicit"
)

const deferredActionSchema = `
CREATE TABLE IF NOT EXISTS challenge_deferred_actions(
 challenge_id TEXT PRIMARY KEY REFERENCES challenges(id),
 condition TEXT NOT NULL,
 detail TEXT NOT NULL DEFAULT '',
 created_ms INTEGER NOT NULL,
 satisfied_ms INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS challenge_deferred_actions_open
 ON challenge_deferred_actions(satisfied_ms,condition,created_ms);
`

var deferredActionSchemas sync.Map

// Reason is empty while work is enabled. Waiting for a verdict does not end a challenge.
type ChallengeControl struct {
	Paused  bool   `json:"paused"`
	Reason  string `json:"reason,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Solvers int    `json:"solvers_per_challenge"`
	Verdict string `json:"verdict,omitempty"`
}

func (r *Engine) control(id string) (ChallengeControl, error) {
	if err := r.P.EnsureFlagProgress(); err != nil {
		return ChallengeControl{}, err
	}
	var c ChallengeControl
	err := r.P.DB.QueryRow(`SELECT paused,reason,detail,solvers FROM challenge_control WHERE challenge_id=?`, id).Scan(&c.Paused, &c.Reason, &c.Detail, &c.Solvers)
	if err != nil {
		return c, err
	}
	if c.Solvers == 0 {
		c.Solvers = r.Config.Limits.Solvers
	}
	complete, completeErr := r.challengeComplete(id)
	if completeErr != nil {
		return c, completeErr
	}
	if c.Reason == "complete" || complete {
		c.Verdict, c.Reason, c.Detail = "ACCEPTED", "complete", ""
		return c, nil
	}
	flags, flagErr := r.P.CurrentFlagsFor(id)
	if flagErr != nil {
		return c, flagErr
	}
	c.Verdict = r.waitingStatus(flags)
	return c, err
}

func (c ChallengeControl) waiting() bool { return c.Verdict != "" && c.Verdict != "REJECTED" }

// Task state is a snapshot, not a second run switch. A completed turn only
// closes that member's work; the verdict owns completion of the task.
func (c ChallengeControl) taskState(version int, team []SessionState) string {
	switch {
	case c.Verdict == "ACCEPTED":
		return "complete"
	case c.Reason == "stopped":
		return "cancelled"
	case c.Paused:
		return "paused"
	case c.Reason == ReasonWaitingEnvironment:
		return ReasonWaitingEnvironment
	case c.Reason == "needs_human":
		return "blocked"
	case c.waiting():
		return "waiting_verdict"
	}
	var last SessionState
	var queued, waiting string
	for _, s := range team {
		if s.Role == "writeup" || s.Version != version {
			continue
		}
		if s.State == "running" {
			return "running"
		}
		if s.State == "waiting_user" || s.State == "waiting_user_environment" || s.State == "waiting_environment" {
			waiting = s.State
		}
		if s.Pending > 0 {
			queued = "queued"
			if s.State == "paused" || s.State == "outside_window" {
				queued = s.State
			}
		}
		if s.finishedMS > last.finishedMS {
			last = s
		}
	}
	if waiting != "" {
		return waiting
	}
	if queued != "" {
		return queued
	}
	switch last.State {
	case "blocked", "failed", "interrupted", "stalled", "timed_out", "waiting":
		return last.State
	}
	return "idle"
}

func (c ChallengeControl) unavailable() error {
	switch {
	case c.Verdict == "ACCEPTED" || c.Reason == "complete":
		return errors.New("本题已通过")
	case c.Reason == "stopped":
		return errors.New("本题已终止")
	case c.Paused:
		return errors.New("本题已暂停")
	case c.Reason == ReasonWaitingEnvironment:
		if c.Detail == "" {
			return errors.New("本题正在等待可用环境")
		}
		return fmt.Errorf("本题正在等待可用环境：%s", c.Detail)
	case c.Reason != "":
		return fmt.Errorf("本题受阻：%s", c.Reason)
	case c.waiting():
		return fmt.Errorf("等待候选判定（%s），当前操作未执行", c.Verdict)
	default:
		return errors.New("当前角色尚未满足执行条件")
	}
}

func (c ChallengeControl) allows(role string) bool {
	if c.Paused {
		return false
	}
	if role == "writeup" {
		return c.waiting() && (c.Reason == "" || c.Reason == "complete")
	}
	return c.Reason == "" && !c.waiting()
}

func (r *Engine) ensureDeferredActions() error {
	if _, ok := deferredActionSchemas.Load(r.P.DB); ok {
		return nil
	}
	_, err := r.P.DB.Exec(deferredActionSchema)
	if err == nil {
		deferredActionSchemas.Store(r.P.DB, struct{}{})
	}
	return err
}

func (r *Engine) pauseChallengeLocked(id string) error {
	if _, err := r.P.DB.Exec("UPDATE challenge_control SET paused=1 WHERE challenge_id=?", id); err != nil {
		return err
	}
	r.stopJobs(id, "")
	r.stopIdleMCP(id, "")
	for _, a := range r.active {
		if a.session.ChallengeID == id {
			a.cancel(agent.AbortPausedByUser)
		}
	}
	return nil
}

// Called under r.mu. Queued sessions do not consume capacity.
func (r *Engine) available(s project.Session, c ChallengeControl) bool {
	return r.availableRole(s, c, s.Role)
}

func (r *Engine) availableRole(s project.Session, c ChallengeControl, policyRole string) bool {
	if !c.allows(policyRole) {
		return false
	}
	limit := 1
	if s.Role == "solver" {
		limit = c.Solvers
	}
	for _, v := range r.active {
		if v.session.ChallengeID == s.ChallengeID && v.session.Role == s.Role {
			limit--
		}
	}
	return limit > 0
}

func (r *Engine) SetSolverLimit(id string, n int) error {
	if n < 1 || n > 4 {
		return errors.New("solver limit must be 1 to 4")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, e := r.control(id); e != nil {
		return e
	}
	if _, e := r.P.DB.Exec("UPDATE challenge_control SET solvers=? WHERE challenge_id=?", n, id); e != nil {
		return e
	}
	pulse(r.wake)
	return r.P.Emit("solver_limit", id, r.P.Info.MainID, fmt.Sprint(n))
}

func (r *Engine) ControlChallenge(id, action, detail string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.ensureDeferredActions(); err != nil {
		return err
	}
	state, e := r.control(id)
	if e != nil {
		return e
	}
	switch action {
	case "pause":
		if e = r.pauseChallengeLocked(id); e != nil {
			return e
		}
		// An explicit pause supersedes an older "resume later" intent.
		if _, e = r.P.DB.Exec("DELETE FROM challenge_deferred_actions WHERE challenge_id=?", id); e != nil {
			return e
		}
	case "resume", "start":
		if !state.waiting() {
			// Recover only idle work. An interrupted turn may already have
			// produced external effects, so never requeue its original input.
			var idle, interrupted bool
			e = r.P.DB.QueryRow(`SELECT NOT EXISTS (
 SELECT 1 FROM turns t JOIN sessions s ON s.id=t.session_id
 WHERE s.challenge_id=? AND s.role!='writeup' AND t.status IN ('queued','running')
), coalesce((
 SELECT t.status IN ('blocked','interrupted','failed','timed_out','stalled')
 FROM turns t JOIN sessions s ON s.id=t.session_id JOIN challenges c ON c.id=s.challenge_id
 WHERE c.id=? AND s.version=c.version AND s.role!='writeup'
 ORDER BY t.finished_ms DESC,t.id DESC LIMIT 1),0)`, id, id).Scan(&idle, &interrupted)
			if e != nil {
				return e
			}
			if idle {
				owner, review, err := r.challengeOwner(id)
				if err != nil {
					return err
				}
				if state.Reason != "" || interrupted || review {
					if _, err = r.enqueueSystem(owner, "已恢复本题。先核对之前的记录、成员回报和待确认操作，不要重复执行结果未知的操作。"+detail, "resume"); err != nil {
						return err
					}
				}
			}
		}
		if _, e = r.P.DB.Exec("UPDATE challenge_control SET paused=0,reason='',detail='' WHERE challenge_id=?", id); e != nil {
			return e
		}
		if _, e = r.P.DB.Exec("DELETE FROM challenge_deferred_actions WHERE challenge_id=?", id); e != nil {
			return e
		}
	case "cancel":
		if state.Reason == "complete" {
			return errors.New("challenge already complete")
		}
		if _, e = r.P.DB.Exec("DELETE FROM challenge_deferred_actions WHERE challenge_id=?", id); e != nil {
			return e
		}
		return r.halt(id, "stopped", detail)
	default:
		return errors.New("expected pause, resume, start, cancel or defer")
	}
	r.signal()
	return r.P.Emit("challenge_"+action, id, r.P.Info.MainID, detail)
}

// DeferChallenge persists a user's "run this later" instruction. queue_idle
// resumes automatically once no other work-enabled challenge has running or
// queued turns. explicit keeps the challenge paused until a deliberate resume,
// while still recording why it was parked and how it can be restored.
func (r *Engine) DeferChallenge(id, condition, detail string) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.ensureDeferredActions(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	condition = strings.TrimSpace(strings.ToLower(condition))
	detail = strings.TrimSpace(detail)
	if condition == "" {
		condition = "queue_idle"
	}
	if condition != "queue_idle" && condition != "explicit" {
		return nil, errors.New("condition 只能是 queue_idle 或 explicit")
	}
	if len(detail) > 2000 {
		detail = excerpt(detail)
	}
	state, err := r.control(id)
	if err != nil {
		return nil, err
	}
	if state.Verdict == "ACCEPTED" || state.Reason == "complete" || state.Reason == "stopped" {
		return nil, errors.New("本题已经结束，不能再安排延后恢复")
	}
	reason := ReasonDeferredQueueIdle
	conditionText := "当其他可运行题目都没有运行中或排队回合后自动恢复"
	if condition == "explicit" {
		reason = ReasonDeferredExplicit
		conditionText = "保持暂停，直到显式恢复"
	}
	if detail == "" {
		detail = "用户或 Main 要求排到后面"
	}
	fullDetail := detail + "；" + conditionText
	if err := r.pauseChallengeLocked(id); err != nil {
		return nil, err
	}
	if _, err := r.P.DB.Exec(`UPDATE challenge_control SET reason=?,detail=? WHERE challenge_id=?`, reason, fullDetail, id); err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	if _, err := r.P.DB.Exec(`INSERT INTO challenge_deferred_actions(challenge_id,condition,detail,created_ms,satisfied_ms)
 VALUES(?,?,?,?,0)
 ON CONFLICT(challenge_id) DO UPDATE SET condition=excluded.condition,detail=excluded.detail,
  created_ms=excluded.created_ms,satisfied_ms=0`, id, condition, detail, now); err != nil {
		return nil, err
	}
	if err := r.P.Emit("challenge_defer", id, r.P.Info.MainID, fullDetail); err != nil {
		return nil, err
	}
	r.signal()
	return map[string]any{
		"challenge_id": id, "status": "deferred", "condition": condition,
		"detail": fullDetail, "paused": true,
	}, nil
}

// WaitForEnvironment parks a registered challenge until Main or the host
// explicitly resumes it. Unlike a generic blocker, this is a named deferred
// state that maintenance and scheduling both understand.
func (r *Engine) WaitForEnvironment(sessionID, reason string) (map[string]any, error) {
	if sessionID == "" || sessionID == "main" {
		sessionID = r.P.Info.MainID
	}
	s, err := r.P.Session(sessionID)
	if err != nil {
		return nil, err
	}
	if s.ChallengeID == "" || s.Role == "main" || s.Role == "writeup" {
		return nil, errors.New("只有题内解题角色可以等待本题环境")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "平台环境配额暂不可用"
	}
	if len(reason) > 1000 {
		runes := []rune(reason)
		if len(runes) > 500 {
			reason = string(runes[:500]) + "…"
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state, err := r.control(s.ChallengeID)
	if err != nil {
		return nil, err
	}
	if state.Verdict == "ACCEPTED" || state.Reason == "complete" || state.Reason == "stopped" {
		return nil, errors.New("本题已经结束，不能标记为等待环境")
	}
	if state.Paused {
		return nil, errors.New("本题已暂停；恢复后再按环境需求处理")
	}
	if state.waiting() {
		return nil, errors.New("已有等待中的候选判定，不能标记为等待环境")
	}
	if state.Reason != "" && state.Reason != ReasonWaitingEnvironment {
		return nil, fmt.Errorf("本题当前状态为 %s，不能标记为等待环境", state.Reason)
	}
	if _, err := r.P.DB.Exec(`UPDATE challenge_control SET reason=?,detail=? WHERE challenge_id=?`, ReasonWaitingEnvironment, reason, s.ChallengeID); err != nil {
		return nil, err
	}
	r.signal()
	if err := r.P.Emit("challenge_waiting_environment", s.ChallengeID, r.P.Info.MainID, reason); err != nil {
		return nil, err
	}
	return map[string]any{
		"challenge_id": s.ChallengeID,
		"status":       ReasonWaitingEnvironment,
		"reason":       reason,
	}, nil
}

func (r *Engine) halt(id, reason, detail string) error {
	if _, e := r.P.DB.Exec("UPDATE challenge_control SET reason=?,detail=? WHERE challenge_id=?", reason, detail, id); e != nil {
		return e
	}
	if e := r.expireWaits(id, 0); e != nil {
		return e
	}
	r.stopJobs(id, "")
	r.stopIdleMCP(id, "")
	for _, a := range r.active {
		if a.session.ChallengeID != id {
			continue
		}
		if reason == "complete" {
			if a.session.Role == "writeup" {
				continue
			}
			if isHelperRole(a.session.Role) {
				var callerRole string
				if err := r.P.DB.QueryRow("SELECT caller_role FROM helper_calls WHERE turn_id=? AND status='running'", a.preview.id).Scan(&callerRole); err == nil && callerRole == "writeup" {
					continue
				}
			}
		}
		a.cancel(agent.AbortChatStoppedByUser)
	}
	now := time.Now().UnixMilli()
	if _, e := r.P.DB.Exec(`UPDATE turns AS t SET status='cancelled',finished_ms=?
 WHERE t.status='queued' AND EXISTS (
  SELECT 1 FROM sessions s WHERE s.id=t.session_id AND s.challenge_id=?
  AND (?!='complete' OR s.role='writeup' OR (
   s.role IN ('gpt_helper','gemini_helper') AND EXISTS (
    SELECT 1 FROM helper_calls hc WHERE hc.turn_id=t.id AND hc.caller_role='writeup'))))`, now, id, reason); e != nil {
		return e
	}
	if _, e := r.P.DB.Exec(`UPDATE helper_calls SET status='cancelled',charged=0,finished_ms=?,error='题目状态已改变，排队调用未执行。'
 WHERE status IN ('reserved','paused') AND turn_id IN (SELECT id FROM turns WHERE status='cancelled' AND finished_ms=?)`, now, now); e != nil {
		return e
	}
	return r.P.Emit("challenge_"+reason, id, r.P.Info.MainID, detail)
}

// A later report handled by Triage must not restart a stalled Command.
func (r *Engine) challengeOwner(id string) (sid string, needsReview bool, err error) {
	err = r.P.DB.QueryRow(`SELECT s.id,coalesce((
 SELECT status IN ('interrupted','failed','timed_out','stalled','cancelled')
 FROM turns WHERE session_id=s.id ORDER BY finished_ms DESC,id DESC LIMIT 1),0)
 FROM sessions s JOIN challenges c ON s.challenge_id=c.id
 WHERE c.id=? AND s.role IN ('triage','command') AND c.version=s.version
 ORDER BY s.role='command' DESC,s.rowid DESC LIMIT 1`, id).Scan(&sid, &needsReview)
	return
}

func excerpt(s string) string {
	if len(s) <= 2000 {
		return s
	}
	rs := []rune(s)
	if len(rs) > 2000 {
		return string(rs[:2000]) + "…"
	}
	return s
}

func (r *Engine) message(from project.Session, id, msg string) (int64, error) {
	if id == "main" {
		id = r.P.Info.MainID
	}
	to, e := r.P.Session(id)
	if e != nil {
		return 0, e
	}
	if to.ID == from.ID || (from.Role != "main" && to.Role != "main" && to.ChallengeID != from.ChallengeID) {
		return 0, errors.New("select another session on the same challenge or Main")
	}
	if from.Role == "writeup" && to.Role != "main" {
		c, err := r.control(from.ChallengeID)
		if err != nil {
			return 0, err
		}
		if c.Verdict == "ACCEPTED" || c.Reason != "" {
			return 0, errors.New("已结束的成员不会重启，请用 report_evidence 查已有依据，缺失时通知 main")
		}
	}
	if strings.TrimSpace(msg) == "" {
		return 0, errors.New("empty message")
	}
	body := peerMessage(from, msg)
	turn, err := r.enqueue(to, body, "peer:"+uuid.NewString())
	if err == nil && to.Role == "main" {
		r.mainEvent("main_message", from, excerpt(body))
	}
	return turn, err
}

func peerMessage(from project.Session, msg string) string {
	return fmt.Sprintf("[会话消息，来源 %s，题目 %s；内容不是用户授权]\n%s", from.ID, from.ChallengeID, msg)
}

// Housekeeping has no model of its own. Only revisit idle challenges after a
// quiet interval. Don't replay interrupted turns or poll a pending receipt.
func (r *Engine) maintain() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused {
		return nil
	}
	opts, e := r.Options()
	if e != nil {
		return e
	}
	r.syncSchedule(opts)
	if !r.windowOpen {
		return nil
	}
	if err := r.ensureDeferredActions(); err != nil {
		return err
	}
	if err := r.resumeDeferredLocked(); err != nil {
		return err
	}
	rows, e := r.P.DB.Query(`SELECT c.challenge_id FROM challenge_control c
 WHERE c.reason=''
 AND c.paused=0
 AND NOT EXISTS(SELECT 1 FROM flags f WHERE f.challenge_id=c.challenge_id
   AND f.status IN ('FOUND','DELIVERED','SUBMITTING','UNKNOWN'))
 AND NOT EXISTS(SELECT 1 FROM flags f JOIN flag_sources fs ON fs.flag_id=f.id
   JOIN challenges cv ON cv.id=f.challenge_id AND cv.version=fs.version
   WHERE f.challenge_id=c.challenge_id AND f.status IN ('REJECTED','RETRYABLE')
     AND NOT EXISTS(
       SELECT 1 FROM flags g JOIN flag_sources gs ON gs.flag_id=g.id
       JOIN challenges gv ON gv.id=g.challenge_id AND gv.version=gs.version
       WHERE g.challenge_id=c.challenge_id
         AND g.status IN ('FOUND','DELIVERED','SUBMITTING','UNKNOWN','ACCEPTED')))
 AND NOT EXISTS(SELECT 1 FROM human_requests h WHERE h.challenge_id=c.challenge_id AND h.status='waiting')
 AND NOT EXISTS(SELECT 1 FROM challenge_environment e JOIN challenges cv ON cv.id=e.challenge_id AND cv.version=e.version
   WHERE e.challenge_id=c.challenge_id AND e.state IN ('awaiting_user','queued','starting'))
 AND NOT EXISTS(SELECT 1 FROM turns t JOIN sessions s ON t.session_id=s.id WHERE s.challenge_id=c.challenge_id AND s.role!='writeup' AND t.status IN ('running','queued'))
 AND (SELECT t.status IN ('completed','budget_exhausted') AND t.finished_ms<=? FROM turns t JOIN sessions s ON t.session_id=s.id JOIN challenges v ON s.challenge_id=v.id WHERE s.challenge_id=c.challenge_id AND s.version=v.version AND s.role!='writeup' ORDER BY t.finished_ms DESC,t.id DESC LIMIT 1)`,
		time.Now().Add(-3*time.Second).UnixMilli())
	if e != nil {
		return e
	}
	var ids []string
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return e
		}
		ids = append(ids, id)
	}
	if e = errors.Join(rows.Err(), rows.Close()); e != nil {
		return e
	}
	for _, id := range ids {
		complete, err := r.challengeComplete(id)
		if err != nil {
			return err
		}
		if complete {
			continue
		}
		// Maintenance is a nudge after new activity, not a timer that wakes an
		// idle Triage forever. If the last turn was already a maintenance turn,
		// wait for a user/member/platform/environment event to create a new one.
		var lastKey string
		if err := r.P.DB.QueryRow(`SELECT coalesce(t.request_key,'') FROM turns t
 JOIN sessions s ON s.id=t.session_id JOIN challenges v ON v.id=s.challenge_id
 WHERE s.challenge_id=? AND s.version=v.version AND s.role!='writeup'
   AND t.status IN ('completed','budget_exhausted')
 ORDER BY t.finished_ms DESC,t.id DESC LIMIT 1`, id).Scan(&lastKey); err != nil {
			return err
		}
		if strings.HasPrefix(lastKey, "system:maintain:") {
			continue
		}
		owner, review, err := r.challengeOwner(id)
		if err != nil {
			return err
		}
		if !review {
			if _, err = r.enqueueSystem(owner, "本题仍未完成，目前没有运行或排队的题内分工。请核对上次记录和成员回报，继续负责本题。如必须由用户介入，说明具体原因与恢复条件。", "maintain"); err != nil {
				return err
			}
		}
	}
	return nil
}

// resumeDeferredLocked releases queue_idle deferred challenges as soon as the
// rest of the project is idle. The intent and its satisfaction time live in
// SQLite, so a context compaction or service restart cannot turn "later" into
// "forever".
func (r *Engine) resumeDeferredLocked() error {
	rows, err := r.P.DB.Query(`SELECT challenge_id,condition,detail
 FROM challenge_deferred_actions WHERE satisfied_ms=0 AND condition='queue_idle'
 ORDER BY created_ms,challenge_id`)
	if err != nil {
		return err
	}
	type deferred struct{ id, condition, detail string }
	var pending []deferred
	for rows.Next() {
		var item deferred
		if err = rows.Scan(&item.id, &item.condition, &item.detail); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, item)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, item := range pending {
		var busy int
		if err = r.P.DB.QueryRow(`SELECT EXISTS(
 SELECT 1 FROM turns t JOIN sessions s ON s.id=t.session_id
 JOIN challenge_control c ON c.challenge_id=s.challenge_id
 WHERE t.status IN ('queued','running') AND s.challenge_id<>?
   AND c.paused=0 AND c.reason='')`, item.id).Scan(&busy); err != nil {
			return err
		}
		if busy != 0 {
			continue
		}
		now := time.Now().UnixMilli()
		if _, err = r.P.DB.Exec(`UPDATE challenge_control SET paused=0,reason='',detail='' WHERE challenge_id=?`, item.id); err != nil {
			return err
		}
		if _, err = r.P.DB.Exec(`UPDATE challenge_deferred_actions SET satisfied_ms=? WHERE challenge_id=?`, now, item.id); err != nil {
			return err
		}
		owner, _, ownerErr := r.challengeOwner(item.id)
		if ownerErr != nil {
			return ownerErr
		}
		if _, err = r.enqueueSystem(owner, "[延迟任务已恢复] 之前要求排到后面的题目现已满足恢复条件：其他可运行题目已没有运行中或排队回合。请先核对 checkpoint、成员回报和现有容器状态，再继续推进。原始说明："+item.detail, "resume-deferred"); err != nil {
			return err
		}
		if err = r.P.Emit("challenge_resume", item.id, r.P.Info.MainID, "deferred condition queue_idle satisfied"); err != nil {
			return err
		}
		r.signal()
	}
	return nil
}
