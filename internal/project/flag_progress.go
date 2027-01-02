package project

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/dbschema"
	"github.com/google/uuid"
)

const flagProgressSchema = `
CREATE TABLE IF NOT EXISTS flag_progress(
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
CREATE TABLE IF NOT EXISTS hint_redemptions(
 id TEXT PRIMARY KEY,
 challenge_id TEXT NOT NULL REFERENCES challenges(id),
 version INTEGER NOT NULL,
 reason TEXT NOT NULL,
 result TEXT NOT NULL,
 decision_json TEXT NOT NULL DEFAULT '',
 created_ms INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS hint_redemptions_challenge
 ON hint_redemptions(challenge_id,version,created_ms,id);
CREATE TABLE IF NOT EXISTS hint_policy(
 challenge_id TEXT PRIMARY KEY REFERENCES challenges(id),
 version INTEGER NOT NULL,
 hint_limit INTEGER NOT NULL DEFAULT 0,
 updated_ms INTEGER NOT NULL
);
`

// FlagProgress is the platform-authoritative answer state for a challenge
// revision. Both Manual and Auto projects use it.
type FlagProgress struct {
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

type HintRecord struct {
	ID          string `json:"id"`
	ChallengeID string `json:"challenge_id"`
	Version     int    `json:"version"`
	Reason      string `json:"reason"`
	Result      string `json:"result"`
	Decision    string `json:"decision,omitempty"`
	CreatedMS   int64  `json:"created_ms"`
}

func (p *Project) ensureFlagProgress() error {
	p.progressOnce.Do(func() {
		if _, err := p.DB.Exec(flagProgressSchema); err != nil {
			p.progressErr = err
			return
		}
		if p.progressErr = dbschema.EnsureColumns(p.DB, "hint_redemptions",
			dbschema.Column{Name: "decision_json", Definition: "TEXT NOT NULL DEFAULT ''"}); p.progressErr != nil {
			return
		}
		// The previous automatic-only ledger used auto_* names. Copy it once
		// so existing deployed projects keep their progress and Hint history.
		for _, table := range []struct {
			old, new, columns string
		}{
			{"auto_progress", "flag_progress", "challenge_id,version,flag_count,correct_flag_count,cumulative_score,total_score,is_completed,evidence,updated_ms"},
			{"auto_hints", "hint_redemptions", "id,challenge_id,version,reason,result,created_ms"},
			{"auto_hint_policy", "hint_policy", "challenge_id,version,hint_limit,updated_ms"},
		} {
			exists, err := tableExists(p.DB, table.old)
			if err != nil {
				p.progressErr = err
				return
			}
			if !exists {
				continue
			}
			if _, err = p.DB.Exec("INSERT OR IGNORE INTO " + table.new + "(" + table.columns + ") SELECT " + table.columns + " FROM " + table.old); err != nil {
				p.progressErr = err
				return
			}
		}
	})
	return p.progressErr
}

func tableExists(db *sql.DB, name string) (bool, error) {
	var found string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (p *Project) EnsureFlagProgress() error { return p.ensureFlagProgress() }

// FlagProgress returns the latest platform-authoritative multi-Flag state.
func (p *Project) FlagProgress(challengeID string, version int) (FlagProgress, error) {
	if err := p.ensureFlagProgress(); err != nil {
		return FlagProgress{}, err
	}
	var out FlagProgress
	var completed int
	err := p.DB.QueryRow(`SELECT challenge_id,version,flag_count,correct_flag_count,
 cumulative_score,total_score,is_completed,evidence,updated_ms
 FROM flag_progress WHERE challenge_id=? AND version=?`, challengeID, version).
		Scan(&out.ChallengeID, &out.Version, &out.FlagCount, &out.CorrectFlagCount,
			&out.CumulativeScore, &out.TotalScore, &completed, &out.Evidence, &out.UpdatedMS)
	out.IsCompleted = completed != 0
	return out, err
}

func (p *Project) SetFlagProgress(in FlagProgress) (FlagProgress, error) {
	if err := p.ensureFlagProgress(); err != nil {
		return FlagProgress{}, err
	}
	if in.Version <= 0 || in.FlagCount < 0 || in.CorrectFlagCount < 0 ||
		in.CorrectFlagCount > in.FlagCount && in.FlagCount > 0 {
		return FlagProgress{}, errors.New("invalid flag progress")
	}
	var currentVersion int
	if err := p.DB.QueryRow(`SELECT version FROM challenges WHERE id=?`, in.ChallengeID).Scan(&currentVersion); err != nil {
		return FlagProgress{}, err
	}
	if currentVersion != in.Version {
		return FlagProgress{}, errors.New("flag progress does not match the current source version")
	}
	in.Evidence = strings.TrimSpace(in.Evidence)
	if len(in.Evidence) > 16<<10 {
		return FlagProgress{}, errors.New("flag progress evidence exceeds 16 KiB")
	}
	if in.FlagCount > 0 && in.CorrectFlagCount >= in.FlagCount {
		in.IsCompleted = true
	}
	in.UpdatedMS = time.Now().UnixMilli()
	_, err := p.DB.Exec(`INSERT INTO flag_progress
 (challenge_id,version,flag_count,correct_flag_count,cumulative_score,total_score,is_completed,evidence,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?)
 ON CONFLICT(challenge_id) DO UPDATE SET version=excluded.version,
 flag_count=excluded.flag_count,correct_flag_count=excluded.correct_flag_count,
 cumulative_score=excluded.cumulative_score,total_score=excluded.total_score,
 is_completed=excluded.is_completed,evidence=excluded.evidence,updated_ms=excluded.updated_ms`,
		in.ChallengeID, in.Version, in.FlagCount, in.CorrectFlagCount, in.CumulativeScore,
		in.TotalScore, boolInt(in.IsCompleted), in.Evidence, in.UpdatedMS)
	if err != nil {
		return FlagProgress{}, err
	}
	// Flag progress is structured state read by conversation_get, hint_board
	// and the sidebar. Emitting it as an event used to flood Main's history
	// and inbox with raw JSON system messages; it is not an inbox notification.
	return in, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (p *Project) AcceptedFlagCount(challengeID string, version int) (int, error) {
	if err := p.ensureFlagProgress(); err != nil {
		return 0, err
	}
	var count int
	err := p.DB.QueryRow(`SELECT count(*) FROM flags f
 JOIN flag_sources s ON s.flag_id=f.id
 WHERE f.challenge_id=? AND s.version=? AND f.status='ACCEPTED'`, challengeID, version).Scan(&count)
	return count, err
}

func (p *Project) SetHintLimit(challengeID string, version, limit int) error {
	if err := p.ensureFlagProgress(); err != nil {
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
	_, err := p.DB.Exec(`INSERT INTO hint_policy(challenge_id,version,hint_limit,updated_ms)
 VALUES(?,?,?,?) ON CONFLICT(challenge_id) DO UPDATE SET version=excluded.version,
 hint_limit=excluded.hint_limit,updated_ms=excluded.updated_ms`, challengeID, version, limit, time.Now().UnixMilli())
	return err
}

func (p *Project) HintStatus(challengeID string, version int) (limit, used int, err error) {
	if err = p.ensureFlagProgress(); err != nil {
		return
	}
	err = p.DB.QueryRow(`SELECT coalesce((SELECT hint_limit FROM hint_policy WHERE challenge_id=? AND version=?),0),
 (SELECT count(*) FROM hint_redemptions WHERE challenge_id=? AND version=?)`, challengeID, version, challengeID, version).
		Scan(&limit, &used)
	return
}

func (p *Project) RecordHint(challengeID string, version int, reason, result string) (HintRecord, error) {
	return p.RecordHintDecision(challengeID, version, reason, result, "")
}

func (p *Project) RecordHintDecision(challengeID string, version int, reason, result, decision string) (HintRecord, error) {
	if err := p.ensureFlagProgress(); err != nil {
		return HintRecord{}, err
	}
	reason, result = strings.TrimSpace(reason), strings.TrimSpace(result)
	if reason == "" || len(reason) > 2000 || len(result) > 64<<10 {
		return HintRecord{}, errors.New("invalid hint record")
	}
	limit, used, err := p.HintStatus(challengeID, version)
	if err != nil {
		return HintRecord{}, err
	}
	if limit > 0 && used >= limit {
		return HintRecord{}, errors.New("hint limit reached")
	}
	record := HintRecord{ID: uuid.NewString(), ChallengeID: challengeID, Version: version,
		Reason: reason, Result: result, Decision: strings.TrimSpace(decision), CreatedMS: time.Now().UnixMilli()}
	_, err = p.DB.Exec(`INSERT INTO hint_redemptions(id,challenge_id,version,reason,result,decision_json,created_ms)
 VALUES(?,?,?,?,?,?,?)`, record.ID, record.ChallengeID, record.Version, record.Reason, record.Result, record.Decision, record.CreatedMS)
	if err == nil {
		_ = emit(p.DB, "hint_redeemed", challengeID, "", record.ID)
	}
	return record, err
}

func (p *Project) HintRecords(challengeID string, version int) ([]HintRecord, error) {
	if err := p.ensureFlagProgress(); err != nil {
		return nil, err
	}
	rows, err := p.DB.Query(`SELECT id,challenge_id,version,reason,result,decision_json,created_ms
 FROM hint_redemptions WHERE challenge_id=? AND version=? ORDER BY created_ms,id`, challengeID, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HintRecord{}
	for rows.Next() {
		var record HintRecord
		if err = rows.Scan(&record.ID, &record.ChallengeID, &record.Version, &record.Reason, &record.Result, &record.Decision, &record.CreatedMS); err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}
