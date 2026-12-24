package project

import (
	"fmt"
	"time"
)

// A queued turn with a start time is a continuation. Keep its original ID,
// request key, input and uploads; never synthesize a second user request.
func (p *Project) SetPaused(paused, user bool) error {
	tx, err := p.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE options SET paused=?", paused); err != nil {
		return err
	}
	if paused {
		if _, err = tx.Exec("UPDATE turns SET status='queued' WHERE status='running'"); err != nil {
			return err
		}
	} else if user {
		// Only an explicit resume can continue a service interruption. Inline
		// deliveries belong to that turn; a later independent turn replaces it.
		_, err = tx.Exec(`UPDATE turns AS t SET status='queued',finished_ms=NULL,result=''
 WHERE t.status='interrupted' AND t.started_ms IS NOT NULL
 AND NOT EXISTS (SELECT 1 FROM turns n WHERE n.session_id=t.session_id AND n.id>t.id AND n.status<>'delivered')
 AND (t.session_id=? OR EXISTS (
 SELECT 1 FROM sessions s JOIN challenges c ON c.id=s.challenge_id AND c.version=s.version
 JOIN turn_versions v ON v.turn_id=t.id AND v.version=c.version
 JOIN challenge_control k ON k.challenge_id=c.id
 WHERE s.id=t.session_id AND k.paused=0 AND (k.reason='' OR (s.role='writeup' AND k.reason='complete'))))`, p.Info.MainID)
		if err != nil {
			return err
		}
	}
	if err = emit(tx, "pause_changed", "", p.Info.MainID, fmt.Sprint(paused)); err != nil {
		return err
	}
	return tx.Commit()
}

func (p *Project) StartTurn(s Session, id, started int64) (bool, error) {
	tx, err := p.DB.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE turns SET status='running',started_ms=? WHERE id=? AND session_id=? AND status='queued'", started, id, s.ID)
	if err != nil {
		return false, err
	}
	if n, e := res.RowsAffected(); e != nil || n == 0 {
		return false, e
	}
	if s.ChallengeID != "" {
		if _, err = tx.Exec("INSERT OR REPLACE INTO turn_versions VALUES(?,?)", id, s.Version); err != nil {
			return false, err
		}
	}
	if err = emit(tx, "started", s.ChallengeID, s.ID, s.Role); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// Runtime decides who receives a report. Storage commits the decision, the
// terminal event and the parent's wakeup as one unit.
type TurnEnd struct {
	Status, Result     string
	Event, Summary     string
	Recipient, Message string
	HoldIfIdle         bool
	Progress           string
}

func (p *Project) FinishTurn(s Session, id int64, end TurnEnd) error {
	if end.Status == "paused" {
		// Individual challenge or writeup pause. Project pause already parked
		// all active turns; do not undo a concurrent stop or supersession.
		_, err := p.DB.Exec("UPDATE turns SET status='queued' WHERE id=? AND status='running'", id)
		return err
	}
	tx, err := p.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	res, err := tx.Exec("UPDATE turns SET status=?,result=?,finished_ms=? WHERE id=? AND status='running'", end.Status, end.Result, now, id)
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e != nil || n == 0 {
		return e
	}
	if err = emit(tx, end.Status, s.ChallengeID, s.ID, end.Result); err != nil {
		return err
	}
	if end.HoldIfIdle {
		res, err = tx.Exec(`UPDATE challenge_control SET reason='needs_human',detail=?
 WHERE challenge_id=? AND reason='' AND NOT EXISTS(
 SELECT 1 FROM turns t JOIN sessions s ON s.id=t.session_id
 WHERE s.challenge_id=? AND s.version=? AND t.status IN ('running','queued'))`, end.Summary, s.ChallengeID, s.ChallengeID, s.Version)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			end.Event, end.Recipient, end.Progress = "child_result", "", ""
		}
	}
	if end.Event != "" {
		if err = emit(tx, end.Event, s.ChallengeID, s.ID, end.Summary); err != nil {
			return err
		}
	}
	if end.Progress != "" {
		if err = emit(tx, "progress", s.ChallengeID, p.Info.MainID, end.Progress); err != nil {
			return err
		}
	}
	if end.Recipient != "" {
		if _, err = tx.Exec(InsertTurn, end.Recipient, end.Message, now, fmt.Sprintf("report:%d", id)); err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO events(created_ms,kind,challenge_id,session_id,detail) SELECT ?,'queued',coalesce(challenge_id,''),id,role FROM sessions WHERE id=?", now, end.Recipient); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (p *Project) TurnCounts() (running, queued int, err error) {
	err = p.DB.QueryRow("SELECT (SELECT count(*) FROM turns WHERE status='running'),(SELECT count(*) FROM turns WHERE status='queued')").Scan(&running, &queued)
	return
}
func (p *Project) EventCursor() (id int64, err error) {
	err = p.DB.QueryRow("SELECT coalesce(max(id),0) FROM events").Scan(&id)
	return
}

const InsertTurn = "INSERT INTO turns(session_id,message,queued_ms,request_key) VALUES(?,?,?,NULLIF(?,'')) ON CONFLICT(request_key) DO NOTHING"
