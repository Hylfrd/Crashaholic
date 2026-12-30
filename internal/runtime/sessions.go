package runtime

import (
	"errors"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

// StopTurn applies only to the execution shown when the user clicked.
// A paused turn may resume with the same ID and a different start time.
func (r *Runtime) StopTurn(id string, turnID, startedMS int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.active[id]
	if !ok || v.preview.id != turnID || v.preview.started != startedMS {
		return errors.New("该轮已结束或已切换")
	}
	v.cancel(agent.AbortChatStoppedByUser)
	r.stopIdleMCP("", id)
	for _, j := range r.jobs {
		if j.owner == id && j.turnID == turnID && j.running() {
			j.cancel()
			<-j.done
		}
	}
	return nil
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
	r.stopIdleMCP("", id)
	now := time.Now().UnixMilli()
	tx, err := r.P.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE turns SET status='cancelled',result='会话已停止，排队消息未执行。',finished_ms=? WHERE session_id=? AND status='queued'", now, id); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE helper_calls SET status='cancelled',charged=0,finished_ms=?,error='会话已停止，排队消息未执行。'
 WHERE helper_session_id=? AND status IN ('reserved','paused')`, now, id); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.clearSessionScratch(id)
	return nil
}
func (r *Runtime) Refresh(id string) (project.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.active[id]; ok {
		return project.Session{}, errors.New("session busy")
	}
	return r.P.RefreshSource(id)
}
