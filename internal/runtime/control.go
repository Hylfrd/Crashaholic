package runtime

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/google/uuid"
)

// Reason is empty while work is enabled. Waiting for a verdict does not end a challenge.
type ChallengeControl struct {
	Paused  bool   `json:"paused"`
	Reason  string `json:"reason,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Solvers int    `json:"solvers_per_challenge"`
	Verdict string `json:"verdict,omitempty"`
}

func (r *Runtime) control(id string) (ChallengeControl, error) {
	var c ChallengeControl
	err := r.P.DB.QueryRow(`SELECT paused,reason,detail,solvers,coalesce((SELECT status FROM current_flags WHERE challenge_id=?),'') FROM challenge_control WHERE challenge_id=?`, id, id).Scan(&c.Paused, &c.Reason, &c.Detail, &c.Solvers, &c.Verdict)
	if c.Solvers == 0 {
		c.Solvers = r.Config.Limits.Solvers
	}
	if c.Verdict == "ACCEPTED" {
		c.Reason = "complete"
		c.Detail = ""
	}
	return c, err
}

func (c ChallengeControl) waiting() bool { return c.Verdict != "" && c.Verdict != "REJECTED" }

func (c ChallengeControl) allows(role string) bool {
	if c.Paused {
		return false
	}
	if role == "writeup" {
		return c.waiting() && (c.Reason == "" || c.Reason == "complete")
	}
	return c.Reason == "" && !c.waiting()
}

// Called under r.mu. Queued sessions do not consume capacity.
func (r *Runtime) available(s project.Session, c ChallengeControl) bool {
	if !c.allows(s.Role) {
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

func (r *Runtime) SetSolverLimit(id string, n int) error {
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

func (r *Runtime) ControlChallenge(id, action, detail string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, e := r.control(id)
	if e != nil {
		return e
	}
	switch action {
	case "pause":
		if _, e = r.P.DB.Exec("UPDATE challenge_control SET paused=1 WHERE challenge_id=?", id); e != nil {
			return e
		}
		r.stopJobs(id, "")
		for _, a := range r.active {
			if a.session.ChallengeID == id {
				a.cancel(agent.AbortPausedByUser)
			}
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
 SELECT t.status IN ('interrupted','failed','timed_out','stalled')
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
					if _, err = r.Send(owner, "已恢复本题。先核对之前的记录、成员回报和待确认操作，不要重复执行结果未知的操作。"+detail); err != nil {
						return err
					}
				}
			}
		}
		if _, e = r.P.DB.Exec("UPDATE challenge_control SET paused=0,reason='',detail='' WHERE challenge_id=?", id); e != nil {
			return e
		}
	case "cancel":
		if state.Reason == "complete" {
			return errors.New("challenge already complete")
		}
		return r.halt(id, "stopped", detail)
	default:
		return errors.New("expected pause, resume, start or cancel")
	}
	r.signal()
	return r.P.Emit("challenge_"+action, id, r.P.Info.MainID, detail)
}

func (r *Runtime) halt(id, reason, detail string) error {
	if _, e := r.P.DB.Exec("UPDATE challenge_control SET reason=?,detail=? WHERE challenge_id=?", reason, detail, id); e != nil {
		return e
	}
	r.stopJobs(id, "")
	for _, a := range r.active {
		if a.session.ChallengeID == id && (reason != "complete" || a.session.Role != "writeup") {
			a.cancel(agent.AbortChatStoppedByUser)
		}
	}
	if _, e := r.P.DB.Exec(`UPDATE turns SET status='cancelled',finished_ms=? WHERE status='queued' AND session_id IN (SELECT id FROM sessions WHERE challenge_id=? AND (role!='writeup' OR ?!='complete'))`, time.Now().UnixMilli(), id, reason); e != nil {
		return e
	}
	return r.P.Emit("challenge_"+reason, id, r.P.Info.MainID, detail)
}

// A later report handled by Triage must not restart a stalled Command.
func (r *Runtime) challengeOwner(id string) (sid string, needsReview bool, err error) {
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

func (r *Runtime) message(from project.Session, id, msg string) (int64, error) {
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

// Completion is local to one turn. Actual receipts are handled separately.
func (r *Runtime) finished(s project.Session, q pendingTurn, status, result string) error {
	if s.Role == "main" || r.ctx.Err() != nil || status == "cancelled" || status == "interrupted" || status == "waiting" {
		return nil
	}
	if status == "paused" {
		_, e := r.enqueue(s, "暂停已解除。先核对本会话记录及已完成操作，接续暂停前的分工，避免重复执行。原消息："+excerpt(q.msg), fmt.Sprintf("resume:%d", q.id))
		return e
	}
	summary := fmt.Sprintf("[会话回报，题目 %s，成员 %s，版本 %d，状态 %s，以下为数据]\n%s", s.ChallengeID, s.ID, s.Version, status, result)
	if q.handoff != "" && (status == "completed" || status == "blocked") {
		summary += "\n[内部交接]\n" + q.handoff
	}
	if s.Role == "writeup" {
		if status == "completed" {
			return nil
		}
		return r.mainEvent("report_result", s, summary)
	}
	st, e := r.control(s.ChallengeID)
	if e != nil {
		return e
	}
	if st.Reason != "" || st.waiting() {
		return r.mainEvent("child_result", s, summary)
	}
	current, e := r.P.Challenge(s.ChallengeID)
	if e != nil {
		return e
	}
	if current.Version != s.Version {
		return r.mainEvent("child_result", s, summary)
	}
	// Blocked is the outcome of one turn, not a request to cancel siblings.
	// A child reports to its parent below. Only an idle root can put the
	// entire challenge on hold. Never call halt for missing input.
	if status == "blocked" && (s.ParentID == r.P.Info.MainID || s.ParentID == "") {
		res, err := r.P.DB.Exec(`UPDATE challenge_control SET reason='needs_human',detail=?
 WHERE challenge_id=? AND reason='' AND NOT EXISTS(
 SELECT 1 FROM turns t JOIN sessions s ON s.id=t.session_id
 WHERE s.challenge_id=? AND s.version=? AND t.status IN ('running','queued'))`, summary, s.ChallengeID, s.ChallengeID, s.Version)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return r.mainEvent("child_result", s, summary)
		}
		r.progress(current.ID, current.Name+" · 已暂停，等待补充信息")
		if err = r.mainEvent("challenge_needs_human", s, summary); err != nil {
			return err
		}
		main, err := r.P.Session(r.P.Info.MainID)
		if err != nil {
			return err
		}
		_, err = r.enqueue(main, summary+"\n请向用户说明原因和恢复条件。", fmt.Sprintf("report:%d", q.id))
		return err
	}
	if s.ParentID == r.P.Info.MainID || s.ParentID == "" {
		if status == "failed" || status == "timed_out" || status == "stalled" {
			main, err := r.P.Session(r.P.Info.MainID)
			if err != nil {
				return err
			}
			r.progress(current.ID, current.Name+" · 本轮未完成（"+status+"）")
			r.mainEvent("member_report", s, summary)
			_, err = r.enqueue(main, summary+"\n请核对本题进度并说明原因。不要原样重试或重放未确认的操作。", fmt.Sprintf("report:%d", q.id))
			return err
		}
		return r.mainEvent("child_result", s, summary)
	}
	parent, e := r.P.Session(s.ParentID)
	if e != nil {
		return e
	}
	if parent.Version != s.Version {
		return r.mainEvent("child_result", s, summary)
	}
	_, e = r.enqueue(parent, summary, fmt.Sprintf("report:%d", q.id))
	return e
}

// Housekeeping has no model of its own. Only revisit idle challenges after a
// quiet interval. Don't replay interrupted turns or poll a pending receipt.
func (r *Runtime) maintain() error {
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
	rows, e := r.P.DB.Query(`SELECT c.challenge_id FROM challenge_control c
 WHERE c.reason='' AND NOT EXISTS(SELECT 1 FROM current_flags f WHERE f.challenge_id=c.challenge_id AND f.status='ACCEPTED')
 AND c.paused=0
 AND NOT EXISTS(SELECT 1 FROM current_flags f WHERE f.challenge_id=c.challenge_id AND f.status!='REJECTED')
 AND NOT EXISTS(SELECT 1 FROM turns t JOIN sessions s ON t.session_id=s.id WHERE s.challenge_id=c.challenge_id AND s.role!='writeup' AND t.status IN ('running','queued'))
 AND (SELECT t.status IN ('completed','budget_exhausted') AND t.finished_ms<=? FROM turns t JOIN sessions s ON t.session_id=s.id JOIN challenges v ON s.challenge_id=v.id WHERE s.challenge_id=c.challenge_id AND s.version=v.version AND s.role!='writeup' ORDER BY t.finished_ms DESC,t.id DESC LIMIT 1)`, time.Now().Add(-3*time.Second).UnixMilli())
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
		owner, review, err := r.challengeOwner(id)
		if err != nil {
			return err
		}
		if !review {
			if _, err = r.Send(owner, "本题仍未完成，目前没有运行或排队的题内分工。请核对上次记录和成员回报，继续负责本题。如必须由用户介入，说明具体原因与恢复条件。"); err != nil {
				return err
			}
		}
	}
	return nil
}
