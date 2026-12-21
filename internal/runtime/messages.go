package runtime

import (
	"errors"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/project"
)

const insertTurn = "INSERT INTO turns(session_id,message,queued_ms,request_key) VALUES(?,?,?,NULLIF(?,'')) ON CONFLICT(request_key) DO NOTHING"

func (r *Runtime) resumeWithMessage(s project.Session, msg, key string) (int64, error) {
	o, err := r.Options()
	if err != nil {
		return 0, err
	}
	tx, err := r.P.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	var id int64
	if err = tx.QueryRow(insertTurn+" RETURNING id", s.ID, msg, now, key).Scan(&id); err != nil {
		return 0, err
	}
	if _, err = tx.Exec("UPDATE options SET paused=0 WHERE id=1"); err != nil {
		return 0, err
	}
	if _, err = tx.Exec("INSERT INTO events(created_ms,kind,challenge_id,session_id,detail) VALUES(?, 'pause_changed','',?,'false'),(?,'queued','',?,'main')", now, s.ID, now, s.ID); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	o.Paused = false
	r.paused = false
	r.syncSchedule(o)
	r.signal()
	return id, nil
}

func (r *Runtime) enqueue(s project.Session, msg, key string) (int64, error) {
	if strings.TrimSpace(msg) == "" || len(msg) > 1<<20 {
		return 0, errors.New("empty or oversized message")
	}
	if r.ctx.Err() != nil {
		return 0, r.ctx.Err()
	}
	// Only a fresh, valid client message to manual Main acts like pressing P.
	// Persist both changes together; a failed upload or insert must not resume anything.
	if s.Role == "main" && r.P.Info.Mode == "manual" && userTurn(key) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.paused {
			return r.resumeWithMessage(s, msg, key)
		}
	}
	res, err := r.P.DB.Exec(insertTurn, s.ID, msg, time.Now().UnixMilli(), key)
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
