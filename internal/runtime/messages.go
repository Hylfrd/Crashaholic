package runtime

import (
	"errors"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/google/uuid"
)

const insertTurn = project.InsertTurn
const insertTurnPriority = `INSERT INTO turns(session_id,message,queued_ms,request_key,priority)
VALUES(?,?,?,NULLIF(?,''),?) ON CONFLICT(request_key) DO NOTHING`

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
	if err = tx.QueryRow(insertTurnPriority+" RETURNING id", s.ID, msg, now, key, 100).Scan(&id); err != nil {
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
	return r.enqueuePriority(s, msg, key, 0)
}

// enqueuePriority records a queued turn with an explicit scheduler priority.
// Higher values run first within a session; id remains the tie breaker.
func (r *Runtime) enqueuePriority(s project.Session, msg, key string, priority int) (int64, error) {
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
		if r.paused && !r.hold {
			return r.resumeWithMessage(s, msg, key)
		}
	}
	if priority < 0 {
		priority = 0
	}
	if priority > 1000 {
		priority = 1000
	}
	res, err := r.P.DB.Exec(insertTurnPriority, s.ID, msg, time.Now().UnixMilli(), key, priority)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil
	}
	id, _ := res.LastInsertId()
	if s.Role == "solver" {
		if e := r.P.QueueSolverAssignment(s.ID); e != nil {
			return id, e
		}
	}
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
	return r.enqueuePriority(s, msg, "", 100)
}

// enqueueSystem records a host-generated continuation with an explicit
// request key so transcript rendering never mistakes it for user input.
func (r *Runtime) enqueueSystem(id, msg, kind string) (int64, error) {
	if id == "" || id == "main" {
		id = r.P.Info.MainID
	}
	s, err := r.P.Session(id)
	if err != nil {
		return 0, err
	}
	return r.enqueue(s, msg, "system:"+kind+":"+uuid.NewString())
}

// EnqueueAuto inserts one idempotent host-generated Main turn. Automatic
// messages use their own namespace and never inherit direct-user edit tools.
func (r *Runtime) EnqueueAuto(key, msg string) (int64, bool, error) {
	if err := validateAutoTurnKey(key); err != nil {
		return 0, false, err
	}
	s, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return 0, false, err
	}
	id, err := r.enqueue(s, msg, key)
	if err != nil {
		return 0, false, err
	}
	return id, id != 0, nil
}

// enqueueMainUrgent sends a high-priority host notice to Main and merges it
// into an existing queued notice of the same tag. This keeps bursts of user
// help or environment requests from creating a queue of one-message turns.
func (r *Runtime) enqueueMainUrgent(tag, msg string) (int64, error) {
	s, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return 0, err
	}
	prefix := "system:urgent:" + tag + ":"
	var id int64
	var existing string
	err = r.P.DB.QueryRow(`SELECT id,message FROM turns
 WHERE session_id=? AND status='queued' AND request_key LIKE ?
 ORDER BY id LIMIT 1`, s.ID, prefix+"%").Scan(&id, &existing)
	if err == nil {
		if len(existing)+len(msg)+2 <= 512<<10 {
			if _, updateErr := r.P.DB.Exec(`UPDATE turns SET message=? WHERE id=? AND status='queued'`, existing+"\n\n"+msg, id); updateErr != nil {
				return 0, updateErr
			}
			return id, nil
		}
		// The queued digest is full. Open another high-priority turn rather
		// than silently dropping the new request.
	}
	key := prefix + uuid.NewString()
	return r.enqueuePriority(s, msg, key, 80)
}
