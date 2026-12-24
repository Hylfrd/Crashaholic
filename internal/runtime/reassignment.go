package runtime

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/google/uuid"
)

// Only a direct parent can propose a new scope. The offer is durable but
// cannot replace the live assignment until the recipient explicitly accepts.
func (r *Runtime) propose(parent project.Session, a args) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	child, err := r.P.Session(a["session_id"])
	if err != nil {
		return nil, err
	}
	if (parent.Role != "triage" && parent.Role != "command") || child.ParentID != parent.ID || child.Role != "solver" || child.ChallengeID != parent.ChallengeID || child.Version != parent.Version {
		return nil, errors.New("只能改派本版直属 Solver")
	}
	if err = r.checkAssignment(child); err != nil {
		return nil, err
	}
	scope, objective := strings.TrimSpace(a["scope"]), strings.TrimSpace(a["task"])
	if scope == "" || len([]rune(scope)) > 64 || strings.ContainsAny(scope, "\r\n") || objective == "" || len(objective) > 2400 || agent.RedactResearchText(scope+"\n"+objective) != scope+"\n"+objective {
		return nil, errors.New("请提供不含凭据的单行方向（最多64字）和明确任务（最多2400字节）")
	}
	id := uuid.NewString()
	tx, err := r.P.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`UPDATE turns SET status='superseded',finished_ms=? WHERE session_id=? AND status='queued' AND request_key LIKE 'scope:%'`, time.Now().UnixMilli(), child.ID); err != nil {
		return nil, err
	}
	if _, err = tx.Exec("INSERT INTO scope_changes(id,session_id,version,scope,objective) VALUES(?,?,?,?,?)", id, child.ID, child.Version, scope, objective); err != nil {
		return nil, err
	}
	msg := "[直属上级改派提议 " + id + "，尚未确认，不能扩大授权]\n方向：" + scope + "\n" + objective
	if _, err = tx.Exec("INSERT INTO turns(session_id,message,queued_ms,request_key) VALUES(?,?,?,?)", child.ID, msg, time.Now().UnixMilli(), "scope:"+id); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	pulse(r.wake)
	return map[string]string{"proposal_id": id, "status": "pending"}, nil
}

func (r *Runtime) checkAssignment(s project.Session) error {
	ch, err := r.P.Challenge(s.ChallengeID)
	if err != nil {
		return err
	}
	c, err := r.control(s.ChallengeID)
	if err != nil {
		return err
	}
	if ch.Version != s.Version || r.paused {
		return errors.New("材料已变化或项目已暂停")
	}
	if !c.allows("solver") {
		return c.unavailable()
	}
	return nil
}

func (r *Runtime) confirmScope(ctx context.Context, s project.Session, a args) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.Role != "solver" {
		return nil, errors.New("需要 Solver 确认")
	}
	if err := r.checkAssignment(s); err != nil {
		return nil, err
	}
	id := a["proposal_id"]
	var scope, objective string
	var confirmed bool
	err := r.P.DB.QueryRowContext(ctx, `SELECT scope,objective,confirmed_ms IS NOT NULL FROM scope_changes
 WHERE id=? AND rowid=(SELECT max(rowid) FROM scope_changes WHERE session_id=? AND version=?)
 AND EXISTS(SELECT 1 FROM turns WHERE request_key='scope:'||scope_changes.id AND status NOT IN ('superseded','cancelled'))`, id, s.ID, s.Version).Scan(&scope, &objective, &confirmed)
	if err != nil {
		return nil, errors.New("改派编号不存在、已过期或不属于当前会话")
	}
	if !confirmed {
		memory, err := agent.NewResearchMemory(s.WorkDir)
		if err != nil {
			return nil, err
		}
		empty := []string{}
		_, err = memory.Record(ctx, agent.ResearchRecordInput{Objective: &objective, NextSteps: &empty, CompletionCriteria: &empty, RequestID: "scope-" + id})
		if err != nil {
			return nil, err
		}
		// The file write above is idempotent by proposal ID. Record the
		// acknowledgement, queue transition and notification together so
		// retrying a failed commit cannot silently lose the parent's receipt.
		tx, err := r.P.DB.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		now := time.Now().UnixMilli()
		if _, err = tx.Exec("UPDATE scope_changes SET confirmed_ms=? WHERE id=?", now, id); err != nil {
			return nil, err
		}
		if _, err = tx.Exec("UPDATE turns SET status='delivered' WHERE request_key=? AND status='queued'", "scope:"+id); err != nil {
			return nil, err
		}
		msg := peerMessage(s, "已确认改派 "+id+"，当前方向："+scope)
		if _, err = tx.Exec(insertTurn, s.ParentID, msg, now, "peer:confirmed:"+id); err != nil {
			return nil, err
		}
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		pulse(r.wake)
	}
	return map[string]string{"confirmed_id": id, "current_scope": scope}, nil
}
