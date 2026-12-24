package runtime

import (
	"errors"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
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
