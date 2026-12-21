package runtime

import (
	"database/sql"
	"errors"
	"sync"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/norma/llm"
)

// Context is the most recent provider request (input + output). Total is the
// lifetime sum, including work done before context compaction.
type SessionTokens struct {
	Override, Active string
	Total, Context   int64
	Model            string
	Window           int
}

func initTokenUsage(db *sql.DB) error {
	var exists bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='session_tokens')").Scan(&exists); err != nil || exists {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Older projects only have cumulative harness snapshots. Take differences
	// within each run. A fresh prompt can reset the cumulative count.
	_, err = tx.Exec(`
 CREATE TABLE session_tokens (
  session_id TEXT PRIMARY KEY REFERENCES sessions(id),
  total INTEGER NOT NULL, last_context INTEGER NOT NULL,
  model TEXT NOT NULL, window_tokens INTEGER NOT NULL
 );
 WITH history AS (
   SELECT id,session_id,kind,detail,
     sum(kind='started') OVER (PARTITION BY session_id ORDER BY id) AS run
   FROM events WHERE kind IN ('started','usage')
 ), samples AS (
   SELECT id,session_id,run,
    CASE WHEN json_valid(detail) THEN
     coalesce(json_extract(detail,'$.input_tokens'),0)+coalesce(json_extract(detail,'$.output_tokens'),0)
    ELSE 0 END AS amount
   FROM history WHERE kind='usage'
 ), changes AS (
   SELECT id, session_id, amount,
     lag(amount,1,0) OVER (PARTITION BY session_id,run ORDER BY id) AS prev
   FROM samples WHERE amount>0
 ), deltas AS (
   SELECT session_id, CASE WHEN amount<prev THEN amount ELSE amount-prev END AS used,
     row_number() OVER (PARTITION BY session_id ORDER BY id DESC) AS rn FROM changes
 )
 INSERT INTO session_tokens
 SELECT session_id,sum(used),max(CASE WHEN rn=1 THEN used ELSE 0 END),'',0
 FROM deltas WHERE session_id IN (SELECT id FROM sessions) GROUP BY session_id;`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Runtime) tokenObserver(s project.Session, cfg agent.Config) *agent.ModelObserver {
	var mu sync.Mutex
	var current int64
	return &agent.ModelObserver{
		Started: func() {
			mu.Lock()
			defer mu.Unlock()
			current = 0
			if s.ChallengeID != "" {
				if _, err := r.P.DB.Exec("INSERT INTO usage(challenge_id,calls) VALUES(?,1) ON CONFLICT(challenge_id) DO UPDATE SET calls=calls+1", s.ChallengeID); err != nil {
					r.mainEvent("usage_error", s, err.Error())
				}
			}
		},
		Usage: func(u llm.Usage) {
			// The adapters include cached tokens in the input count already.
			delta := int64(u.InputTokens) + int64(u.OutputTokens)
			if delta <= 0 {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			current += delta
			_, err := r.P.DB.Exec(`INSERT INTO session_tokens(session_id,total,last_context,model,window_tokens)
   VALUES (?,?,?,?,?) ON CONFLICT(session_id) DO UPDATE SET
   total=total+excluded.total, last_context=excluded.last_context,
   model=excluded.model,window_tokens=excluded.window_tokens`, s.ID, delta, current, cfg.Model, cfg.CompactionWindow())
			if err != nil {
				r.mainEvent("usage_error", s, err.Error())
			}
		},
	}
}

func (r *Runtime) TokenUsage() (map[string]SessionTokens, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows, err := r.P.DB.Query(`SELECT s.id,coalesce(t.total,0),coalesce(t.last_context,0),
 coalesce(t.model,''),coalesce(t.window_tokens,0),coalesce(m.profile,'')
 FROM sessions s LEFT JOIN session_tokens t ON s.id=t.session_id
 LEFT JOIN session_models m ON s.id=m.session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]SessionTokens{}
	for rows.Next() {
		var id string
		var u SessionTokens
		if err = rows.Scan(&id, &u.Total, &u.Context, &u.Model, &u.Window, &u.Override); err != nil {
			return nil, err
		}
		u.Active = u.Override
		if running, ok := r.active[id]; ok {
			u.Active = running.profile
		}
		out[id] = u
	}
	return out, rows.Err()
}

// A running turn keeps the configuration it was dispatched with.
func (r *Runtime) SetSessionModel(id, profile string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.P.Session(id); err != nil {
		return err
	}
	if profile != "" {
		if m, ok := r.Config.Models[profile]; !ok || m.Name == "" {
			return errors.New("此模型尚未配置")
		}
	}
	var err error
	if profile == "" {
		_, err = r.P.DB.Exec("DELETE FROM session_models WHERE session_id=?", id)
	} else {
		_, err = r.P.DB.Exec("INSERT INTO session_models(session_id,profile) VALUES(?,?) ON CONFLICT(session_id) DO UPDATE SET profile=excluded.profile", id, profile)
	}
	if err == nil {
		pulse(r.wake)
	}
	return err
}
