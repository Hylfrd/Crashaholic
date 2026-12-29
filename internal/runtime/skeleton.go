package runtime

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

// RecordSkeleton puts a discovered automatic candidate on screen immediately,
// before Main has fetched details or attachments. It is a display/intake
// skeleton, not a Challenge: it does not consume admission capacity or start
// Triage. The first real Import promotes it and removes the skeleton.
func (r *Runtime) RecordSkeleton(server, externalID, name, difficulty string) error {
	server, externalID, name = strings.TrimSpace(server), strings.TrimSpace(externalID), strings.TrimSpace(name)
	if server == "" || externalID == "" {
		return nil
	}
	if name == "" {
		name = externalID
	}
	var exists bool
	if err := r.P.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id=?)`, server, externalID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		_, err := r.P.DB.Exec(`DELETE FROM challenge_skeletons WHERE server=? AND external_id=?`, server, externalID)
		return err
	}
	var had bool
	var oldName, oldDifficulty string
	err := r.P.DB.QueryRow(`SELECT name,difficulty FROM challenge_skeletons WHERE server=? AND external_id=?`, server, externalID).Scan(&oldName, &oldDifficulty)
	had = err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	now := time.Now().UnixMilli()
	if had {
		if name == "" {
			name = oldName
		}
		if difficulty == "" {
			difficulty = oldDifficulty
		}
		_, err = r.P.DB.Exec(`UPDATE challenge_skeletons SET name=?,difficulty=?,updated_ms=? WHERE server=? AND external_id=?`, name, difficulty, now, server, externalID)
		return err
	}
	if _, err = r.P.DB.Exec(`INSERT INTO challenge_skeletons(server,external_id,name,difficulty,status,created_ms,updated_ms)
 VALUES(?,?,?,?,'material_pending',?,?)`, server, externalID, name, difficulty, now, now); err != nil {
		return err
	}
	_ = r.P.Emit("challenge_discovered", "", r.P.Info.MainID, fmt.Sprintf("%s（external_id=%s）", name, externalID))
	return nil
}

func (r *Runtime) promoteSkeleton(c project.Challenge) error {
	if c.ExternalID == "" || c.Source == "" {
		return nil
	}
	var difficulty string
	err := r.P.DB.QueryRow(`SELECT difficulty FROM challenge_skeletons WHERE server=? AND external_id=?`, c.Source, c.ExternalID).Scan(&difficulty)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		if strings.TrimSpace(difficulty) != "" {
			if _, err = r.P.DB.Exec(`INSERT INTO challenge_meta(challenge_id,difficulty,updated_ms) VALUES(?,?,?)
 ON CONFLICT(challenge_id) DO UPDATE SET difficulty=excluded.difficulty,updated_ms=excluded.updated_ms`,
				c.ID, difficulty, time.Now().UnixMilli()); err != nil {
				return err
			}
		}
		if _, err = r.P.DB.Exec(`DELETE FROM challenge_skeletons WHERE server=? AND external_id=?`, c.Source, c.ExternalID); err != nil {
			return err
		}
	}
	// Keep the latest known difficulty if the skeleton was already promoted
	// and a later version arrives without one.
	if strings.TrimSpace(difficulty) == "" {
		_ = r.P.DB.QueryRow(`SELECT difficulty FROM challenge_meta WHERE challenge_id=?`, c.ID).Scan(&difficulty)
	}
	if _, err = r.P.DB.Exec(`INSERT INTO challenge_meta(challenge_id,difficulty,updated_ms) VALUES(?,?,?)
 ON CONFLICT(challenge_id) DO UPDATE SET difficulty=CASE WHEN excluded.difficulty<>'' THEN excluded.difficulty ELSE challenge_meta.difficulty END,
 updated_ms=excluded.updated_ms`, c.ID, difficulty, time.Now().UnixMilli()); err != nil {
		return err
	}
	return nil
}

// setChallengeDifficulty records the difficulty reported by a platform
// observation. It is used for automatic-project environment prioritization
// (easy first) without changing the immutable source snapshot digest.
func (r *Runtime) setChallengeDifficulty(challengeID, difficulty string) error {
	challengeID, difficulty = strings.TrimSpace(challengeID), strings.TrimSpace(difficulty)
	if challengeID == "" || difficulty == "" {
		return nil
	}
	_, err := r.P.DB.Exec(`INSERT INTO challenge_meta(challenge_id,difficulty,updated_ms) VALUES(?,?,?)
 ON CONFLICT(challenge_id) DO UPDATE SET difficulty=excluded.difficulty,updated_ms=excluded.updated_ms`,
		challengeID, difficulty, time.Now().UnixMilli())
	return err
}

// pendingChallenges returns lightweight conversation entries for skeletons
// that have no real challenge row yet.
func (r *Runtime) pendingChallenges() ([]map[string]any, error) {
	rows, err := r.P.DB.Query(`SELECT s.server,s.external_id,s.name,s.difficulty,s.created_ms
 FROM challenge_skeletons s
 WHERE NOT EXISTS(SELECT 1 FROM challenges c WHERE c.source=s.server AND c.external_id=s.external_id)
 ORDER BY s.created_ms,s.server,s.external_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var server, externalID, name, difficulty string
		var created int64
		if err := rows.Scan(&server, &externalID, &name, &difficulty, &created); err != nil {
			return nil, err
		}
		id := "pending:" + server + ":" + externalID
		item := map[string]any{
			"control": ChallengeControl{}, "task_state": "material_pending",
			"challenge": project.Challenge{
				ID: id, Name: name, ExternalID: externalID, Source: server,
				Category: "待确认", Version: 0,
			},
			"sessions": []SessionState{}, "writeup": "",
			"writeup_state": "not_started", "model_calls": int64(0),
			"pending": true, "difficulty": difficulty,
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
