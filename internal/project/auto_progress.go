package project

import (
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const autoProgressSchema = `
CREATE TABLE IF NOT EXISTS auto_progress(
 challenge_id TEXT PRIMARY KEY REFERENCES challenges(id),
 version INTEGER NOT NULL,
 flag_count INTEGER NOT NULL DEFAULT 0,
 correct_flag_count INTEGER NOT NULL DEFAULT 0,
 cumulative_score INTEGER NOT NULL DEFAULT 0,
 total_score INTEGER NOT NULL DEFAULT 0,
 is_completed INTEGER NOT NULL DEFAULT 0,
 evidence TEXT NOT NULL DEFAULT '',
 updated_ms INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS auto_hints(
 id TEXT PRIMARY KEY,
 challenge_id TEXT NOT NULL REFERENCES challenges(id),
 version INTEGER NOT NULL,
 reason TEXT NOT NULL,
 result TEXT NOT NULL,
 created_ms INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS auto_hints_challenge
 ON auto_hints(challenge_id,version,created_ms,id);
CREATE TABLE IF NOT EXISTS auto_hint_policy(
 challenge_id TEXT PRIMARY KEY REFERENCES challenges(id),
 version INTEGER NOT NULL,
 hint_limit INTEGER NOT NULL DEFAULT 0,
 updated_ms INTEGER NOT NULL
);
`

type AutoProgress struct {
	ChallengeID      string `json:"challenge_id"`
	Version          int    `json:"version"`
	FlagCount        int    `json:"flag_count"`
	CorrectFlagCount int    `json:"correct_flag_count"`
	CumulativeScore  int    `json:"cumulative_score"`
	TotalScore       int    `json:"total_score"`
	IsCompleted      bool   `json:"is_completed"`
	Evidence         string `json:"evidence,omitempty"`
	UpdatedMS        int64  `json:"updated_ms"`
}

type AutoHintRecord struct {
	ID          string `json:"id"`
	ChallengeID string `json:"challenge_id"`
	Version     int    `json:"version"`
	Reason      string `json:"reason"`
	Result      string `json:"result"`
	CreatedMS   int64  `json:"created_ms"`
}

func (p *Project) ensureAutoProgress() error {
	p.autoOnce.Do(func() {
		_, p.autoErr = p.DB.Exec(autoProgressSchema)
	})
	return p.autoErr
}

func (p *Project) EnsureAutoProgress() error { return p.ensureAutoProgress() }

// AutoProgress returns the latest platform-authoritative multi-flag state.
func (p *Project) AutoProgress(challengeID string, version int) (AutoProgress, error) {
	if err := p.ensureAutoProgress(); err != nil {
		return AutoProgress{}, err
	}
	var out AutoProgress
	var completed int
	err := p.DB.QueryRow(`SELECT challenge_id,version,flag_count,correct_flag_count,
 cumulative_score,total_score,is_completed,evidence,updated_ms
 FROM auto_progress WHERE challenge_id=? AND version=?`, challengeID, version).
		Scan(&out.ChallengeID, &out.Version, &out.FlagCount, &out.CorrectFlagCount,
			&out.CumulativeScore, &out.TotalScore, &completed, &out.Evidence, &out.UpdatedMS)
	out.IsCompleted = completed != 0
	return out, err
}

func (p *Project) SetAutoProgress(in AutoProgress) (AutoProgress, error) {
	if err := p.ensureAutoProgress(); err != nil {
		return AutoProgress{}, err
	}
	if in.Version <= 0 || in.FlagCount < 0 || in.CorrectFlagCount < 0 ||
		in.CorrectFlagCount > in.FlagCount && in.FlagCount > 0 {
		return AutoProgress{}, errors.New("invalid automatic flag progress")
	}
	var currentVersion int
	if err := p.DB.QueryRow(`SELECT version FROM challenges WHERE id=?`, in.ChallengeID).Scan(&currentVersion); err != nil {
		return AutoProgress{}, err
	}
	if currentVersion != in.Version {
		return AutoProgress{}, errors.New("automatic progress does not match the current source version")
	}
	in.Evidence = strings.TrimSpace(in.Evidence)
	if len(in.Evidence) > 16<<10 {
		return AutoProgress{}, errors.New("automatic progress evidence exceeds 16 KiB")
	}
	in.UpdatedMS = time.Now().UnixMilli()
	_, err := p.DB.Exec(`INSERT INTO auto_progress
 (challenge_id,version,flag_count,correct_flag_count,cumulative_score,total_score,is_completed,evidence,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?)
 ON CONFLICT(challenge_id) DO UPDATE SET version=excluded.version,
 flag_count=excluded.flag_count,correct_flag_count=excluded.correct_flag_count,
 cumulative_score=excluded.cumulative_score,total_score=excluded.total_score,
 is_completed=excluded.is_completed,evidence=excluded.evidence,updated_ms=excluded.updated_ms`,
		in.ChallengeID, in.Version, in.FlagCount, in.CorrectFlagCount, in.CumulativeScore,
		in.TotalScore, boolInt(in.IsCompleted), in.Evidence, in.UpdatedMS)
	if err != nil {
		return AutoProgress{}, err
	}
	_ = emit(p.DB, "auto_progress", in.ChallengeID, "", in.Evidence)
	return in, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (p *Project) AutoAcceptedFlagCount(challengeID string, version int) (int, error) {
	if err := p.ensureAutoProgress(); err != nil {
		return 0, err
	}
	var count int
	err := p.DB.QueryRow(`SELECT count(*) FROM flags f
 JOIN flag_sources s ON s.flag_id=f.id
 WHERE f.challenge_id=? AND s.version=? AND f.status='ACCEPTED'`, challengeID, version).Scan(&count)
	return count, err
}

func (p *Project) SetAutoHintLimit(challengeID string, version, limit int) error {
	if err := p.ensureAutoProgress(); err != nil {
		return err
	}
	if limit < 0 {
		return errors.New("hint limit must not be negative")
	}
	var current int
	if err := p.DB.QueryRow(`SELECT version FROM challenges WHERE id=?`, challengeID).Scan(&current); err != nil {
		return err
	}
	if current != version {
		return errors.New("hint policy does not match the current source version")
	}
	_, err := p.DB.Exec(`INSERT INTO auto_hint_policy(challenge_id,version,hint_limit,updated_ms)
 VALUES(?,?,?,?) ON CONFLICT(challenge_id) DO UPDATE SET version=excluded.version,
 hint_limit=excluded.hint_limit,updated_ms=excluded.updated_ms`, challengeID, version, limit, time.Now().UnixMilli())
	return err
}

func (p *Project) AutoHintStatus(challengeID string, version int) (limit, used int, err error) {
	if err = p.ensureAutoProgress(); err != nil {
		return
	}
	err = p.DB.QueryRow(`SELECT coalesce((SELECT hint_limit FROM auto_hint_policy WHERE challenge_id=? AND version=?),0),
 (SELECT count(*) FROM auto_hints WHERE challenge_id=? AND version=?)`, challengeID, version, challengeID, version).
		Scan(&limit, &used)
	return
}

func (p *Project) RecordAutoHint(challengeID string, version int, reason, result string) (AutoHintRecord, error) {
	if err := p.ensureAutoProgress(); err != nil {
		return AutoHintRecord{}, err
	}
	reason, result = strings.TrimSpace(reason), strings.TrimSpace(result)
	if reason == "" || len(reason) > 2000 || len(result) > 64<<10 {
		return AutoHintRecord{}, errors.New("invalid hint record")
	}
	limit, used, err := p.AutoHintStatus(challengeID, version)
	if err != nil {
		return AutoHintRecord{}, err
	}
	if limit > 0 && used >= limit {
		return AutoHintRecord{}, errors.New("hint limit reached")
	}
	record := AutoHintRecord{ID: uuid.NewString(), ChallengeID: challengeID, Version: version,
		Reason: reason, Result: result, CreatedMS: time.Now().UnixMilli()}
	_, err = p.DB.Exec(`INSERT INTO auto_hints(id,challenge_id,version,reason,result,created_ms)
 VALUES(?,?,?,?,?,?)`, record.ID, record.ChallengeID, record.Version, record.Reason, record.Result, record.CreatedMS)
	if err == nil {
		_ = emit(p.DB, "auto_hint", challengeID, "", record.ID)
	}
	return record, err
}

func (p *Project) AutoHintRecords(challengeID string, version int) ([]AutoHintRecord, error) {
	if err := p.ensureAutoProgress(); err != nil {
		return nil, err
	}
	rows, err := p.DB.Query(`SELECT id,challenge_id,version,reason,result,created_ms
 FROM auto_hints WHERE challenge_id=? AND version=? ORDER BY created_ms,id`, challengeID, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AutoHintRecord{}
	for rows.Next() {
		var record AutoHintRecord
		if err = rows.Scan(&record.ID, &record.ChallengeID, &record.Version, &record.Reason, &record.Result, &record.CreatedMS); err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}
