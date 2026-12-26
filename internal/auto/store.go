// Package auto implements the host-side coordinator for automatic projects.
// It consumes Runtime's canonical platform event stream and owns backlog and
// admission capacity; Runtime remains the only MCP transport owner.
package auto

import (
	"database/sql"
	"errors"
	"time"
)

const autoSchema = `
CREATE TABLE IF NOT EXISTS auto_policy(
 id INTEGER PRIMARY KEY CHECK(id=1),
 max_active_challenges INTEGER NOT NULL DEFAULT 5,
 updated_ms INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS auto_seen(
 server TEXT NOT NULL,
 external_id TEXT NOT NULL,
 name TEXT NOT NULL DEFAULT '',
 difficulty TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL,
 first_seen_ms INTEGER NOT NULL,
 updated_ms INTEGER NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(server,external_id)
);
CREATE INDEX IF NOT EXISTS auto_seen_backlog ON auto_seen(server,status,first_seen_ms,external_id);
CREATE TABLE IF NOT EXISTS auto_batch(
 id TEXT PRIMARY KEY,
 server TEXT NOT NULL,
 request_key TEXT NOT NULL UNIQUE,
 candidate_ids TEXT NOT NULL,
 message TEXT NOT NULL,
 status TEXT NOT NULL,
 turn_id INTEGER NOT NULL DEFAULT 0,
 created_ms INTEGER NOT NULL,
 updated_ms INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS auto_batch_status ON auto_batch(status,created_ms,id);
CREATE TABLE IF NOT EXISTS auto_reservation(
 server TEXT NOT NULL,
 external_id TEXT NOT NULL,
 batch_id TEXT NOT NULL,
 PRIMARY KEY(server,external_id,batch_id)
);
`

type Policy struct {
	MaxActiveChallenges int   `json:"max_active_challenges"`
	UpdatedMS           int64 `json:"updated_ms,omitempty"`
}

func ensureStore(db *sql.DB) error {
	if _, err := db.Exec(autoSchema); err != nil {
		return err
	}
	if err := ensureSeenDifficulty(db); err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`INSERT OR IGNORE INTO auto_policy(id,max_active_challenges,updated_ms) VALUES(1,5,?)`, now); err != nil {
		return err
	}
	// Existing platform challenges already belong to the project ledger. They
	// must never be rediscovered as new backlog after enabling or upgrading.
	if _, err := db.Exec(`INSERT OR IGNORE INTO auto_seen(server,external_id,name,status,first_seen_ms,updated_ms)
 SELECT source,external_id,name,'admitted',?,? FROM challenges WHERE source<>'' AND external_id<>''`, now, now); err != nil {
		return err
	}
	// Older builds permanently marked candidates failed after three deferred
	// Main turns. Visibility reconciliation will hide genuinely unavailable
	// rows; visible rows return to the backlog instead of being lost forever.
	_, err := db.Exec(`UPDATE auto_seen SET status='backlog',attempts=0,updated_ms=0 WHERE status='failed'`)
	return err
}

// Existing automatic projects predate the difficulty hint used by the
// environment scheduler. Add the column in place; old rows stay unknown.
func ensureSeenDifficulty(db *sql.DB) error {
	rows, err := db.Query("PRAGMA table_info(auto_seen)")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var fallback any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &fallback, &primary); err != nil {
			rows.Close()
			return err
		}
		if name == "difficulty" {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err = db.Exec("ALTER TABLE auto_seen ADD COLUMN difficulty TEXT NOT NULL DEFAULT ''")
	return err
}

func readPolicy(db *sql.DB) (Policy, error) {
	var p Policy
	if err := db.QueryRow(`SELECT max_active_challenges,updated_ms FROM auto_policy WHERE id=1`).Scan(&p.MaxActiveChallenges, &p.UpdatedMS); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Policy{}, errors.New("automatic project policy is missing")
		}
		return Policy{}, err
	}
	return p, nil
}

func writePolicy(db *sql.DB, maxActive int) (Policy, error) {
	if maxActive < 1 || maxActive > 20 {
		return Policy{}, errors.New("max active challenges must be between 1 and 20")
	}
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`UPDATE auto_policy SET max_active_challenges=?,updated_ms=? WHERE id=1`, maxActive, now); err != nil {
		return Policy{}, err
	}
	return Policy{MaxActiveChallenges: maxActive, UpdatedMS: now}, nil
}
