package autonomy

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

const autonomySchema = `
CREATE TABLE IF NOT EXISTS auto_run(
 id INTEGER PRIMARY KEY CHECK(id=1),
 provider TEXT NOT NULL,
 phase TEXT NOT NULL,
 started_ms INTEGER NOT NULL,
 deadline_ms INTEGER NOT NULL DEFAULT 0,
 finished_ms INTEGER NOT NULL DEFAULT 0,
 last_sync_ms INTEGER NOT NULL DEFAULT 0,
 last_error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS auto_challenges(
 external_id TEXT PRIMARY KEY,
 name TEXT NOT NULL,
 description TEXT NOT NULL,
 difficulty TEXT NOT NULL DEFAULT '',
 level INTEGER NOT NULL DEFAULT 0,
 total_score INTEGER NOT NULL DEFAULT 0,
 cumulative_score INTEGER NOT NULL DEFAULT 0,
 flag_count INTEGER NOT NULL DEFAULT 0,
 correct_flag_count INTEGER NOT NULL DEFAULT 0,
 is_completed INTEGER NOT NULL DEFAULT 0,
 container_status TEXT NOT NULL DEFAULT '',
 addresses TEXT NOT NULL DEFAULT '[]',
 completion_rule TEXT NOT NULL DEFAULT 'provider',
 hint_limit INTEGER NOT NULL DEFAULT 0,
 hints_used INTEGER NOT NULL DEFAULT 0,
 created_ms INTEGER NOT NULL,
 updated_ms INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS auto_settings(
 id INTEGER PRIMARY KEY CHECK(id=1),
 max_environments INTEGER NOT NULL,
 max_solvers INTEGER NOT NULL,
 default_completion_rule TEXT NOT NULL,
 default_hint_limit INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS auto_submissions(
 id TEXT PRIMARY KEY,
 challenge_id TEXT NOT NULL REFERENCES auto_challenges(external_id),
 value TEXT NOT NULL,
 evidence TEXT NOT NULL DEFAULT '',
 state TEXT NOT NULL DEFAULT 'candidate',
 correct INTEGER NOT NULL DEFAULT 0,
 complete INTEGER NOT NULL DEFAULT 0,
 duplicate INTEGER NOT NULL DEFAULT 0,
 matched_flag_index INTEGER,
 awarded INTEGER NOT NULL DEFAULT 0,
 cumulative_score INTEGER NOT NULL DEFAULT 0,
 correct_flag_count INTEGER NOT NULL DEFAULT 0,
 total_flag_count INTEGER NOT NULL DEFAULT 0,
 receipt TEXT NOT NULL DEFAULT '',
 created_ms INTEGER NOT NULL,
 submitted_ms INTEGER NOT NULL DEFAULT 0,
 UNIQUE(challenge_id,value)
);
CREATE INDEX IF NOT EXISTS auto_submissions_challenge
 ON auto_submissions(challenge_id,created_ms,id);
CREATE TABLE IF NOT EXISTS auto_accepted_flags(
 id TEXT PRIMARY KEY,
 challenge_id TEXT NOT NULL REFERENCES auto_challenges(external_id),
 submission_id TEXT NOT NULL UNIQUE REFERENCES auto_submissions(id),
 platform_flag_index INTEGER,
 value TEXT NOT NULL,
 awarded INTEGER NOT NULL DEFAULT 0,
 accepted_ms INTEGER NOT NULL,
 UNIQUE(challenge_id,value)
);
CREATE UNIQUE INDEX IF NOT EXISTS auto_accepted_one_index
 ON auto_accepted_flags(challenge_id,platform_flag_index)
 WHERE platform_flag_index IS NOT NULL;
CREATE TABLE IF NOT EXISTS auto_hints(
 id TEXT PRIMARY KEY,
 challenge_id TEXT NOT NULL REFERENCES auto_challenges(external_id),
 reason TEXT NOT NULL,
 text TEXT NOT NULL,
 created_ms INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS auto_environments(
 challenge_id TEXT PRIMARY KEY REFERENCES auto_challenges(external_id),
 lease_id TEXT NOT NULL,
 state TEXT NOT NULL,
 addresses TEXT NOT NULL DEFAULT '[]',
 updated_ms INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS auto_sessions(
 id TEXT PRIMARY KEY,
 role TEXT NOT NULL,
 challenge_id TEXT NOT NULL DEFAULT '',
 task TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL,
 result TEXT NOT NULL DEFAULT '',
 error TEXT NOT NULL DEFAULT '',
 created_ms INTEGER NOT NULL,
 started_ms INTEGER NOT NULL DEFAULT 0,
 finished_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS auto_sessions_status
 ON auto_sessions(status,created_ms,id);
CREATE TABLE IF NOT EXISTS auto_turns(
 id INTEGER PRIMARY KEY,
 session_id TEXT NOT NULL,
 role TEXT NOT NULL,
 challenge_id TEXT NOT NULL DEFAULT '',
 source TEXT NOT NULL DEFAULT 'system',
 message TEXT NOT NULL,
 status TEXT NOT NULL,
 result TEXT NOT NULL DEFAULT '',
 error TEXT NOT NULL DEFAULT '',
 preview TEXT NOT NULL DEFAULT '',
 tool_name TEXT NOT NULL DEFAULT '',
 tool_detail TEXT NOT NULL DEFAULT '',
 created_ms INTEGER NOT NULL,
 started_ms INTEGER NOT NULL DEFAULT 0,
 finished_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS auto_turns_session
 ON auto_turns(session_id,id);
CREATE INDEX IF NOT EXISTS auto_turns_status
 ON auto_turns(status,id);
CREATE TABLE IF NOT EXISTS auto_activities(
 id INTEGER PRIMARY KEY,
 turn_id INTEGER NOT NULL REFERENCES auto_turns(id) ON DELETE CASCADE,
 session_id TEXT NOT NULL,
 call_id TEXT NOT NULL,
 name TEXT NOT NULL,
 status TEXT NOT NULL,
 instruction TEXT NOT NULL DEFAULT '',
 result TEXT NOT NULL DEFAULT '',
 created_ms INTEGER NOT NULL,
 updated_ms INTEGER NOT NULL,
 UNIQUE(turn_id,call_id)
);
CREATE INDEX IF NOT EXISTS auto_activities_turn
 ON auto_activities(turn_id,id);
CREATE TABLE IF NOT EXISTS auto_events(
 id INTEGER PRIMARY KEY,
 kind TEXT NOT NULL,
 challenge_id TEXT NOT NULL DEFAULT '',
 session_id TEXT NOT NULL DEFAULT '',
 detail TEXT NOT NULL DEFAULT '',
 created_ms INTEGER NOT NULL
);
`

type ChallengeProgress struct {
	ExternalID       string   `json:"external_id"`
	Name             string   `json:"name"`
	Description      string   `json:"description"`
	Difficulty       string   `json:"difficulty,omitempty"`
	Level            int      `json:"level,omitempty"`
	TotalScore       int      `json:"total_score,omitempty"`
	CumulativeScore  int      `json:"cumulative_score,omitempty"`
	FlagCount        int      `json:"flag_count"`
	CorrectFlagCount int      `json:"correct_flag_count"`
	IsCompleted      bool     `json:"is_completed"`
	ContainerStatus  string   `json:"container_status,omitempty"`
	Addresses        []string `json:"addresses,omitempty"`
	CompletionRule   string   `json:"completion_rule"`
	HintLimit        int      `json:"hint_limit"`
	HintsUsed        int      `json:"hints_used"`
	AcceptedFlags    int      `json:"accepted_flags"`
	UpdatedMS        int64    `json:"updated_ms"`
}

type FlagPolicy struct {
	CompletionRule string `json:"completion_rule"`
	HintLimit      int    `json:"hint_limit"`
}

type Submission struct {
	ID               string `json:"id"`
	ChallengeID      string `json:"challenge_id"`
	Value            string `json:"value"`
	Evidence         string `json:"evidence,omitempty"`
	State            string `json:"state"`
	Correct          bool   `json:"correct"`
	Complete         bool   `json:"complete"`
	Duplicate        bool   `json:"duplicate"`
	MatchedFlagIndex *int   `json:"matched_flag_index,omitempty"`
	Awarded          int    `json:"awarded"`
	CumulativeScore  int    `json:"cumulative_score"`
	CorrectFlagCount int    `json:"correct_flag_count"`
	TotalFlagCount   int    `json:"total_flag_count"`
	Receipt          string `json:"receipt,omitempty"`
	CreatedMS        int64  `json:"created_ms"`
	SubmittedMS      int64  `json:"submitted_ms,omitempty"`
}

type EnvironmentState struct {
	ChallengeID string   `json:"challenge_id"`
	LeaseID     string   `json:"lease_id"`
	State       string   `json:"state"`
	Addresses   []string `json:"addresses"`
	UpdatedMS   int64    `json:"updated_ms"`
}

type SessionRecord struct {
	ID          string `json:"id"`
	Role        string `json:"role"`
	ChallengeID string `json:"challenge_id,omitempty"`
	TurnID      int64  `json:"turn_id,omitempty"`
	Task        string `json:"task,omitempty"`
	Status      string `json:"status"`
	Pending     int    `json:"pending,omitempty"`
	Result      string `json:"result,omitempty"`
	Error       string `json:"error,omitempty"`
	CreatedMS   int64  `json:"created_ms"`
	StartedMS   int64  `json:"started_ms,omitempty"`
	FinishedMS  int64  `json:"finished_ms,omitempty"`
}

// TurnView is the durable history unit consumed by a TUI projection. It keeps
// input messages, model replies, tool activity, failures, and live previews
// separate from the old interactive runtime's session schema.
type TurnView struct {
	ID          int64          `json:"id"`
	SessionID   string         `json:"session_id"`
	Role        string         `json:"role"`
	ChallengeID string         `json:"challenge_id,omitempty"`
	Source      string         `json:"source"`
	Message     string         `json:"message"`
	Status      string         `json:"status"`
	Result      string         `json:"result,omitempty"`
	Error       string         `json:"error,omitempty"`
	Preview     string         `json:"preview,omitempty"`
	ToolName    string         `json:"tool_name,omitempty"`
	ToolDetail  string         `json:"tool_detail,omitempty"`
	CreatedMS   int64          `json:"created_ms"`
	StartedMS   int64          `json:"started_ms,omitempty"`
	FinishedMS  int64          `json:"finished_ms,omitempty"`
	Activities  []ToolActivity `json:"activities,omitempty"`
}

type ToolActivity struct {
	ID          int64  `json:"id"`
	TurnID      int64  `json:"turn_id"`
	SessionID   string `json:"session_id"`
	CallID      string `json:"call_id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Instruction string `json:"instruction,omitempty"`
	Result      string `json:"result,omitempty"`
	CreatedMS   int64  `json:"created_ms"`
	UpdatedMS   int64  `json:"updated_ms"`
}

type TurnPreview struct {
	ID         int64  `json:"id"`
	SessionID  string `json:"session_id"`
	StartedMS  int64  `json:"started_ms,omitempty"`
	Text       string `json:"text,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Activities int    `json:"activities"`
}

type Event struct {
	ID          int64  `json:"id"`
	Kind        string `json:"kind"`
	ChallengeID string `json:"challenge_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	Detail      string `json:"detail,omitempty"`
	CreatedMS   int64  `json:"created_ms"`
}

type store struct {
	db   *sql.DB
	path string
}

func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.ToSlash(filepath.Join(dir, "auto.db"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", u.String()+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(autonomySchema); err != nil {
		db.Close()
		return nil, err
	}
	return &store{db: db, path: path}, nil
}

func (s *store) close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func nowMS() int64 { return time.Now().UnixMilli() }

func (s *store) initRun(provider string, deadline time.Time, phase string) error {
	var deadlineMS int64
	if !deadline.IsZero() {
		deadlineMS = deadline.UnixMilli()
	}
	_, err := s.db.Exec(`INSERT INTO auto_run(id,provider,phase,started_ms,deadline_ms)
 VALUES(1,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET provider=excluded.provider,
  deadline_ms=CASE WHEN excluded.deadline_ms>0 THEN excluded.deadline_ms ELSE auto_run.deadline_ms END`, provider, phase, nowMS(), deadlineMS)
	return err
}

type storedSettings struct {
	MaxEnvironments       int
	MaxSolvers            int
	DefaultCompletionRule string
	DefaultHintLimit      int
}

func (s *store) initSettings(v storedSettings) (storedSettings, error) {
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO auto_settings
 (id,max_environments,max_solvers,default_completion_rule,default_hint_limit)
 VALUES(1,?,?,?,?)`, v.MaxEnvironments, v.MaxSolvers, v.DefaultCompletionRule, v.DefaultHintLimit); err != nil {
		return storedSettings{}, err
	}
	return s.settings()
}

func (s *store) settings() (storedSettings, error) {
	var v storedSettings
	err := s.db.QueryRow(`SELECT max_environments,max_solvers,default_completion_rule,default_hint_limit
 FROM auto_settings WHERE id=1`).Scan(&v.MaxEnvironments, &v.MaxSolvers, &v.DefaultCompletionRule, &v.DefaultHintLimit)
	return v, err
}

func (s *store) saveSettings(v storedSettings, deadlineMS int64, applyChallenges bool) error {
	if !validCompletionRule(v.DefaultCompletionRule) || v.MaxEnvironments < 1 || v.MaxSolvers < 1 || v.DefaultHintLimit < 0 {
		return errors.New("invalid autonomous runtime settings")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`UPDATE auto_settings SET max_environments=?,max_solvers=?,
 default_completion_rule=?,default_hint_limit=? WHERE id=1`,
		v.MaxEnvironments, v.MaxSolvers, v.DefaultCompletionRule, v.DefaultHintLimit); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE auto_run SET deadline_ms=? WHERE id=1`, deadlineMS); err != nil {
		return err
	}
	if applyChallenges {
		if _, err = tx.Exec(`UPDATE auto_challenges SET completion_rule=?,hint_limit=?,updated_ms=?`,
			v.DefaultCompletionRule, v.DefaultHintLimit, nowMS()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *store) setPhase(phase, lastError string, finished bool) error {
	var finishedMS int64
	if finished {
		finishedMS = nowMS()
	}
	_, err := s.db.Exec(`UPDATE auto_run SET phase=?,last_error=?,finished_ms=CASE WHEN ?>0 THEN ? ELSE finished_ms END WHERE id=1`,
		phase, lastError, finishedMS, finishedMS)
	return err
}

func (s *store) recordEvent(kind, challengeID, sessionID, detail string) (Event, error) {
	e := Event{Kind: kind, ChallengeID: challengeID, SessionID: sessionID, Detail: detail, CreatedMS: nowMS()}
	res, err := s.db.Exec(`INSERT INTO auto_events(kind,challenge_id,session_id,detail,created_ms) VALUES(?,?,?,?,?)`,
		e.Kind, e.ChallengeID, e.SessionID, e.Detail, e.CreatedMS)
	if err != nil {
		return Event{}, err
	}
	e.ID, err = res.LastInsertId()
	return e, err
}

func (s *store) events(after int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT id,kind,challenge_id,session_id,detail,created_ms
 FROM auto_events WHERE id>? ORDER BY id LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err = rows.Scan(&e.ID, &e.Kind, &e.ChallengeID, &e.SessionID, &e.Detail, &e.CreatedMS); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *store) cursor() (int64, error) {
	var id int64
	err := s.db.QueryRow(`SELECT coalesce(max(id),0) FROM auto_events`).Scan(&id)
	return id, err
}

func addressesJSON(values []string) string {
	if values == nil {
		values = []string{}
	}
	b, _ := json.Marshal(values)
	return string(b)
}

func decodeAddresses(raw string) []string {
	var values []string
	if json.Unmarshal([]byte(raw), &values) != nil || values == nil {
		return []string{}
	}
	return values
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (s *store) challenge(id string) (ChallengeProgress, error) {
	c, err := scanChallenge(s.db.QueryRow(`SELECT external_id,name,description,difficulty,level,
 total_score,cumulative_score,flag_count,correct_flag_count,is_completed,container_status,addresses,
 completion_rule,hint_limit,hints_used,
 (SELECT count(*) FROM auto_accepted_flags f WHERE f.challenge_id=auto_challenges.external_id),updated_ms
 FROM auto_challenges WHERE external_id=?`, id))
	return c, err
}

type scanner interface {
	Scan(...any) error
}

func scanChallenge(row scanner) (ChallengeProgress, error) {
	var c ChallengeProgress
	var completed int
	var addresses string
	err := row.Scan(&c.ExternalID, &c.Name, &c.Description, &c.Difficulty, &c.Level,
		&c.TotalScore, &c.CumulativeScore, &c.FlagCount, &c.CorrectFlagCount, &completed,
		&c.ContainerStatus, &addresses, &c.CompletionRule, &c.HintLimit, &c.HintsUsed,
		&c.AcceptedFlags, &c.UpdatedMS)
	c.IsCompleted = completed != 0
	c.Addresses = decodeAddresses(addresses)
	return c, err
}

func (s *store) challenges() ([]ChallengeProgress, error) {
	rows, err := s.db.Query(`SELECT external_id,name,description,difficulty,level,
 total_score,cumulative_score,flag_count,correct_flag_count,is_completed,container_status,addresses,
 completion_rule,hint_limit,hints_used,
 (SELECT count(*) FROM auto_accepted_flags f WHERE f.challenge_id=auto_challenges.external_id),updated_ms
 FROM auto_challenges ORDER BY external_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChallengeProgress{}
	for rows.Next() {
		c, err := scanChallenge(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func validCompletionRule(rule string) bool {
	return rule == "provider" || rule == "any" || rule == "all"
}

func (s *store) setFlagPolicy(challengeID, rule string, hintLimit int) (FlagPolicy, error) {
	if !validCompletionRule(rule) {
		return FlagPolicy{}, errors.New("completion rule must be provider, any, or all")
	}
	if hintLimit < 0 {
		return FlagPolicy{}, errors.New("hint limit must not be negative")
	}
	res, err := s.db.Exec(`UPDATE auto_challenges SET completion_rule=?,hint_limit=?,updated_ms=? WHERE external_id=?`,
		rule, hintLimit, nowMS(), challengeID)
	if err != nil {
		return FlagPolicy{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return FlagPolicy{}, fmt.Errorf("unknown challenge %s", challengeID)
	}
	return FlagPolicy{CompletionRule: rule, HintLimit: hintLimit}, nil
}

func (s *store) reportCandidate(challengeID, value, evidence string) (Submission, error) {
	value, evidence = strings.TrimSpace(value), strings.TrimSpace(evidence)
	if value == "" || len(value) > 4096 {
		return Submission{}, errors.New("candidate flag must contain 1 to 4096 characters")
	}
	if len(evidence) > 64<<10 {
		return Submission{}, errors.New("flag evidence exceeds 64 KiB")
	}
	if _, err := s.challenge(challengeID); err != nil {
		return Submission{}, err
	}
	var id string
	err := s.db.QueryRow(`SELECT id FROM auto_submissions WHERE challenge_id=? AND value=?`, challengeID, value).Scan(&id)
	if err == nil {
		return s.submission(id)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Submission{}, err
	}
	id = uuid.NewString()
	_, err = s.db.Exec(`INSERT INTO auto_submissions(id,challenge_id,value,evidence,state,created_ms)
 VALUES(?,?,?,?,?,?)`, id, challengeID, value, evidence, "candidate", nowMS())
	if err != nil {
		return Submission{}, err
	}
	return s.submission(id)
}

func (s *store) submission(id string) (Submission, error) {
	var out Submission
	var correct, complete, duplicate int
	var matched sql.NullInt64
	err := s.db.QueryRow(`SELECT id,challenge_id,value,evidence,state,correct,complete,duplicate,
 matched_flag_index,awarded,cumulative_score,correct_flag_count,total_flag_count,receipt,created_ms,submitted_ms
 FROM auto_submissions WHERE id=?`, id).Scan(&out.ID, &out.ChallengeID, &out.Value, &out.Evidence, &out.State,
		&correct, &complete, &duplicate, &matched, &out.Awarded, &out.CumulativeScore,
		&out.CorrectFlagCount, &out.TotalFlagCount, &out.Receipt, &out.CreatedMS, &out.SubmittedMS)
	out.Correct, out.Complete, out.Duplicate = correct != 0, complete != 0, duplicate != 0
	if matched.Valid {
		n := int(matched.Int64)
		out.MatchedFlagIndex = &n
	}
	return out, err
}

func (s *store) challengesWithCandidates() ([]ChallengeProgress, error) {
	return s.challenges()
}

func (s *store) pendingSubmissions() ([]Submission, error) {
	rows, err := s.db.Query(`SELECT id FROM auto_submissions WHERE state='candidate' ORDER BY created_ms,id`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	out := make([]Submission, 0, len(ids))
	for _, id := range ids {
		sub, err := s.submission(id)
		if err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, nil
}

func nullableInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func (s *store) recordSubmission(in Submission, result SubmissionResult) (Submission, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Submission{}, err
	}
	defer tx.Rollback()
	now := nowMS()
	state := "rejected"
	if result.Correct {
		state = "accepted"
	}
	if _, err = tx.Exec(`UPDATE auto_submissions SET state=?,correct=?,complete=?,duplicate=?,
 matched_flag_index=?,awarded=?,cumulative_score=?,correct_flag_count=?,total_flag_count=?,receipt=?,submitted_ms=?
 WHERE id=?`, state, boolInt(result.Correct), boolInt(result.Complete), boolInt(result.Duplicate),
		nullableInt(result.MatchedFlagIndex), result.Awarded, result.CumulativeScore, result.CorrectFlagCount,
		result.TotalFlagCount, result.Receipt, now, in.ID); err != nil {
		return Submission{}, err
	}
	if result.Correct {
		_, err = tx.Exec(`INSERT INTO auto_accepted_flags(id,challenge_id,submission_id,platform_flag_index,value,awarded,accepted_ms)
 VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(submission_id) DO NOTHING`, uuid.NewString(), in.ChallengeID, in.ID,
			nullableInt(result.MatchedFlagIndex), in.Value, result.Awarded, now)
		if err != nil {
			return Submission{}, err
		}
	}
	if _, err = tx.Exec(`UPDATE auto_challenges SET
 cumulative_score=CASE WHEN ?>0 THEN ? ELSE cumulative_score END,
 correct_flag_count=CASE WHEN ?>0 OR ?>0 THEN ? ELSE correct_flag_count END,
 flag_count=CASE WHEN ?>0 THEN ? ELSE flag_count END,
 is_completed=CASE WHEN ?>0 THEN 1 ELSE is_completed END,
 updated_ms=? WHERE external_id=?`,
		result.CumulativeScore, result.CumulativeScore, result.CorrectFlagCount, result.TotalFlagCount,
		result.CorrectFlagCount, result.TotalFlagCount, result.TotalFlagCount,
		boolInt(result.Complete), now, in.ChallengeID); err != nil {
		return Submission{}, err
	}
	if err = tx.Commit(); err != nil {
		return Submission{}, err
	}
	return s.submission(in.ID)
}

func (s *store) addHint(challengeID, reason, text string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO auto_hints(id,challenge_id,reason,text,created_ms) VALUES(?,?,?,?,?)`,
		uuid.NewString(), challengeID, reason, text, nowMS()); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE auto_challenges SET hints_used=hints_used+1,updated_ms=? WHERE external_id=?`,
		nowMS(), challengeID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) environment(challengeID string) (EnvironmentState, error) {
	var out EnvironmentState
	var addresses string
	err := s.db.QueryRow(`SELECT challenge_id,lease_id,state,addresses,updated_ms
 FROM auto_environments WHERE challenge_id=?`, challengeID).Scan(&out.ChallengeID, &out.LeaseID, &out.State, &addresses, &out.UpdatedMS)
	out.Addresses = decodeAddresses(addresses)
	return out, err
}

func (s *store) activeEnvironments() ([]EnvironmentState, error) {
	rows, err := s.db.Query(`SELECT challenge_id,lease_id,state,addresses,updated_ms
 FROM auto_environments WHERE state IN ('starting','ready','closing') ORDER BY challenge_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EnvironmentState{}
	for rows.Next() {
		var e EnvironmentState
		var addresses string
		if err = rows.Scan(&e.ChallengeID, &e.LeaseID, &e.State, &addresses, &e.UpdatedMS); err != nil {
			return nil, err
		}
		e.Addresses = decodeAddresses(addresses)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *store) saveEnvironment(e EnvironmentState) error {
	_, err := s.db.Exec(`INSERT INTO auto_environments(challenge_id,lease_id,state,addresses,updated_ms)
 VALUES(?,?,?,?,?)
 ON CONFLICT(challenge_id) DO UPDATE SET lease_id=excluded.lease_id,state=excluded.state,
 addresses=excluded.addresses,updated_ms=excluded.updated_ms`,
		e.ChallengeID, e.LeaseID, e.State, addressesJSON(e.Addresses), e.UpdatedMS)
	return err
}

func (s *store) createSession(id, role, challengeID, task string) (SessionRecord, error) {
	now := nowMS()
	_, err := s.db.Exec(`INSERT INTO auto_sessions(id,role,challenge_id,task,status,created_ms)
 VALUES(?,?,?,?,?,?)`, id, role, challengeID, task, "queued", now)
	if err != nil {
		return SessionRecord{}, err
	}
	return s.session(id)
}

func (s *store) session(id string) (SessionRecord, error) {
	var out SessionRecord
	err := s.db.QueryRow(`SELECT id,role,challenge_id,
 coalesce((SELECT max(t.id) FROM auto_turns t WHERE t.session_id=auto_sessions.id),0),
 task,status,result,error,created_ms,started_ms,finished_ms
 FROM auto_sessions WHERE id=?`, id).Scan(&out.ID, &out.Role, &out.ChallengeID, &out.TurnID,
		&out.Task, &out.Status, &out.Result, &out.Error, &out.CreatedMS, &out.StartedMS, &out.FinishedMS)
	return out, err
}

func (s *store) startSession(id string) error {
	_, err := s.db.Exec(`UPDATE auto_sessions SET status='running',started_ms=? WHERE id=? AND status='queued'`, nowMS(), id)
	return err
}

func (s *store) finishSession(id, result string, runErr error) error {
	status, detail := "completed", ""
	if runErr != nil {
		status, detail = "failed", runErr.Error()
	}
	_, err := s.db.Exec(`UPDATE auto_sessions SET status=?,result=?,error=?,finished_ms=? WHERE id=?`,
		status, result, detail, nowMS(), id)
	return err
}

func (s *store) sessions() ([]SessionRecord, error) {
	rows, err := s.db.Query(`SELECT id,role,challenge_id,
 coalesce((SELECT max(t.id) FROM auto_turns t WHERE t.session_id=auto_sessions.id),0),
 task,status,result,error,created_ms,started_ms,finished_ms
 FROM auto_sessions ORDER BY created_ms,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionRecord{}
	for rows.Next() {
		var v SessionRecord
		if err = rows.Scan(&v.ID, &v.Role, &v.ChallengeID, &v.TurnID, &v.Task, &v.Status, &v.Result, &v.Error,
			&v.CreatedMS, &v.StartedMS, &v.FinishedMS); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *store) runningSessions() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM auto_sessions WHERE status IN ('queued','running')`).Scan(&n)
	return n, err
}

func (s *store) runMeta() (provider, phase string, startedMS, deadlineMS, finishedMS, lastSyncMS int64, lastError string, err error) {
	err = s.db.QueryRow(`SELECT provider,phase,started_ms,deadline_ms,finished_ms,last_sync_ms,last_error FROM auto_run WHERE id=1`).
		Scan(&provider, &phase, &startedMS, &deadlineMS, &finishedMS, &lastSyncMS, &lastError)
	return
}
