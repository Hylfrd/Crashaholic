package project

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const executionStateSchema = `
CREATE TABLE IF NOT EXISTS environment_slots (
 challenge_id TEXT NOT NULL REFERENCES challenges(id),
 slot TEXT NOT NULL,
 revision INTEGER NOT NULL,
 state TEXT NOT NULL,
 kind TEXT NOT NULL DEFAULT '',
 connection TEXT NOT NULL DEFAULT '',
 details TEXT NOT NULL DEFAULT '',
 updated_by TEXT NOT NULL DEFAULT '',
 updated_ms INTEGER NOT NULL,
 PRIMARY KEY(challenge_id,slot)
);
CREATE INDEX IF NOT EXISTS environment_slots_updated
 ON environment_slots(challenge_id,updated_ms DESC);

CREATE TABLE IF NOT EXISTS command_checkpoints (
 id TEXT PRIMARY KEY,
 challenge_id TEXT NOT NULL REFERENCES challenges(id),
 session_id TEXT NOT NULL REFERENCES sessions(id),
 version INTEGER NOT NULL,
 content TEXT NOT NULL,
 created_ms INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS command_checkpoints_latest
 ON command_checkpoints(challenge_id,created_ms DESC,id DESC);

CREATE TABLE IF NOT EXISTS solver_assignments (
 id TEXT PRIMARY KEY,
 challenge_id TEXT NOT NULL REFERENCES challenges(id),
 solver_session_id TEXT NOT NULL UNIQUE REFERENCES sessions(id),
 parent_session_id TEXT NOT NULL REFERENCES sessions(id),
 version INTEGER NOT NULL,
 execution_mode TEXT NOT NULL DEFAULT 'parallel',
 state TEXT NOT NULL DEFAULT 'queued',
 created_ms INTEGER NOT NULL,
 finished_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS solver_assignments_schedule
 ON solver_assignments(challenge_id,state,execution_mode,created_ms,id);
`

// EnvironmentSlot is mutable external resource state. It is deliberately
// separate from source snapshots and their immutable material versions.
type EnvironmentSlot struct {
	ChallengeID string `json:"challenge_id"`
	Slot        string `json:"slot"`
	Revision    int    `json:"revision"`
	State       string `json:"state"`
	Kind        string `json:"kind,omitempty"`
	Connection  string `json:"connection,omitempty"`
	Details     string `json:"details,omitempty"`
	UpdatedBy   string `json:"updated_by,omitempty"`
	UpdatedMS   int64  `json:"updated_ms"`
}

// CommandCheckpoint is authored and owned by one Command session. The host
// only persists immutable revisions and retrieves them.
type CommandCheckpoint struct {
	ID          string `json:"checkpoint_id"`
	ChallengeID string `json:"challenge_id"`
	SessionID   string `json:"command_session_id"`
	Version     int    `json:"version"`
	Content     string `json:"content"`
	CreatedMS   int64  `json:"created_ms"`
}

// CommandCheckpointSummary carries only the metadata needed by status views.
// Checkpoint content remains explicit and is not loaded during UI polling.
type CommandCheckpointSummary struct {
	Count            int    `json:"count"`
	LatestID         string `json:"latest_checkpoint_id,omitempty"`
	CommandSessionID string `json:"command_session_id,omitempty"`
	Version          int    `json:"version,omitempty"`
	CreatedMS        int64  `json:"created_ms,omitempty"`
}

// SolverAssignment records the scheduling semantics of one concrete Solver
// session. It is not a general dependency graph: parallel work shares the
// existing solver pool, while exclusive work gets a challenge-wide window.
type SolverAssignment struct {
	ID              string `json:"assignment_id"`
	ChallengeID     string `json:"challenge_id"`
	SessionID       string `json:"solver_session_id"`
	ParentSessionID string `json:"parent_session_id"`
	Version         int    `json:"version"`
	Mode            string `json:"execution_mode"`
	State           string `json:"state"`
	CreatedMS       int64  `json:"created_ms"`
	FinishedMS      int64  `json:"finished_ms,omitempty"`
}

func (p *Project) ensureExecutionState() error {
	p.stateOnce.Do(func() {
		_, p.stateErr = p.DB.Exec(executionStateSchema)
	})
	return p.stateErr
}

func environmentSlotName(slot string) (string, error) {
	slot = strings.TrimSpace(slot)
	if slot == "" {
		slot = "primary"
	}
	if len(slot) > 64 || strings.ContainsAny(slot, "\r\n\x00") {
		return "", errors.New("invalid environment slot")
	}
	return slot, nil
}

// EnvironmentSlot reads one environment slot. A missing slot is returned as
// sql.ErrNoRows so callers can distinguish "not configured" from invalid data.
func (p *Project) EnvironmentSlot(challengeID, name string) (EnvironmentSlot, error) {
	if err := p.ensureExecutionState(); err != nil {
		return EnvironmentSlot{}, err
	}
	name, err := environmentSlotName(name)
	if err != nil {
		return EnvironmentSlot{}, err
	}
	var e EnvironmentSlot
	err = p.DB.QueryRow(`SELECT challenge_id,slot,revision,state,kind,connection,details,updated_by,updated_ms
 FROM environment_slots WHERE challenge_id=? AND slot=?`, challengeID, name).
		Scan(&e.ChallengeID, &e.Slot, &e.Revision, &e.State, &e.Kind, &e.Connection, &e.Details, &e.UpdatedBy, &e.UpdatedMS)
	return e, err
}

// SetEnvironmentSlot publishes a new mutable environment revision. Identical
// writes are idempotent and do not consume a revision.
func (p *Project) SetEnvironmentSlot(challengeID, name, state, kind, connection, details, updatedBy string) (EnvironmentSlot, bool, error) {
	if err := p.ensureExecutionState(); err != nil {
		return EnvironmentSlot{}, false, err
	}
	name, err := environmentSlotName(name)
	if err != nil {
		return EnvironmentSlot{}, false, err
	}
	state = strings.TrimSpace(state)
	if state == "" {
		state = "ready"
	}
	kind, details, updatedBy = strings.TrimSpace(kind), strings.TrimSpace(details), strings.TrimSpace(updatedBy)
	tx, err := p.DB.Begin()
	if err != nil {
		return EnvironmentSlot{}, false, err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	var current EnvironmentSlot
	err = tx.QueryRow(`SELECT challenge_id,slot,revision,state,kind,connection,details,updated_by,updated_ms
 FROM environment_slots WHERE challenge_id=? AND slot=?`, challengeID, name).
		Scan(&current.ChallengeID, &current.Slot, &current.Revision, &current.State, &current.Kind, &current.Connection, &current.Details, &current.UpdatedBy, &current.UpdatedMS)
	if err == nil && current.State == state && current.Kind == kind && current.Connection == connection &&
		current.Details == details && current.UpdatedBy == updatedBy {
		if err := tx.Commit(); err != nil {
			return EnvironmentSlot{}, false, err
		}
		return current, false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return EnvironmentSlot{}, false, err
	}
	revision := current.Revision + 1
	if current.Revision == 0 {
		revision = 1
	}
	if _, err = tx.Exec(`INSERT INTO environment_slots
 (challenge_id,slot,revision,state,kind,connection,details,updated_by,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?)
 ON CONFLICT(challenge_id,slot) DO UPDATE SET revision=excluded.revision,state=excluded.state,
  kind=excluded.kind,connection=excluded.connection,details=excluded.details,
  updated_by=excluded.updated_by,updated_ms=excluded.updated_ms`,
		challengeID, name, revision, state, kind, connection, details, updatedBy, now); err != nil {
		return EnvironmentSlot{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return EnvironmentSlot{}, false, err
	}
	return EnvironmentSlot{ChallengeID: challengeID, Slot: name, Revision: revision, State: state,
		Kind: kind, Connection: connection, Details: details, UpdatedBy: updatedBy, UpdatedMS: now}, true, nil
}

// SaveCommandCheckpoint persists one immutable checkpoint explicitly created
// by a Command session. It does not trigger on environment, source, or turn
// events; lifecycle decisions remain with Command.
func (p *Project) SaveCommandCheckpoint(sessionID, content string) (CommandCheckpoint, error) {
	if err := p.ensureExecutionState(); err != nil {
		return CommandCheckpoint{}, err
	}
	var s Session
	var challengeVersion int
	err := p.DB.QueryRow(`SELECT s.id,s.role,s.challenge_id,s.version,c.version
 FROM sessions s JOIN challenges c ON c.id=s.challenge_id WHERE s.id=?`, sessionID).
		Scan(&s.ID, &s.Role, &s.ChallengeID, &s.Version, &challengeVersion)
	if err != nil {
		return CommandCheckpoint{}, err
	}
	if s.Role != "command" || s.ChallengeID == "" {
		return CommandCheckpoint{}, errors.New("only a Command session can save a Command checkpoint")
	}
	if s.Version != challengeVersion {
		return CommandCheckpoint{}, errors.New("Command session is not on the current source version")
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return CommandCheckpoint{}, errors.New("checkpoint content is empty")
	}
	c := CommandCheckpoint{ID: uuid.NewString(), ChallengeID: s.ChallengeID, SessionID: s.ID,
		Version: s.Version, Content: content, CreatedMS: time.Now().UnixMilli()}
	_, err = p.DB.Exec(`INSERT INTO command_checkpoints
 (id,challenge_id,session_id,version,content,created_ms) VALUES(?,?,?,?,?,?)`,
		c.ID, c.ChallengeID, c.SessionID, c.Version, c.Content, c.CreatedMS)
	return c, err
}

func (p *Project) CommandCheckpoint(id, challengeID string) (CommandCheckpoint, error) {
	if err := p.ensureExecutionState(); err != nil {
		return CommandCheckpoint{}, err
	}
	var c CommandCheckpoint
	err := p.DB.QueryRow(`SELECT id,challenge_id,session_id,version,content,created_ms
 FROM command_checkpoints WHERE id=? AND (?='' OR challenge_id=?)`, id, challengeID, challengeID).
		Scan(&c.ID, &c.ChallengeID, &c.SessionID, &c.Version, &c.Content, &c.CreatedMS)
	return c, err
}

func (p *Project) LatestCommandCheckpoint(challengeID string) (CommandCheckpoint, error) {
	if err := p.ensureExecutionState(); err != nil {
		return CommandCheckpoint{}, err
	}
	var c CommandCheckpoint
	err := p.DB.QueryRow(`SELECT id,challenge_id,session_id,version,content,created_ms
 FROM command_checkpoints WHERE challenge_id=? ORDER BY created_ms DESC,id DESC LIMIT 1`, challengeID).
		Scan(&c.ID, &c.ChallengeID, &c.SessionID, &c.Version, &c.Content, &c.CreatedMS)
	return c, err
}

func (p *Project) CommandCheckpoints(challengeID string, limit int) ([]CommandCheckpoint, error) {
	if err := p.ensureExecutionState(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 50 {
		limit = 10
	}
	rows, err := p.DB.Query(`SELECT id,challenge_id,session_id,version,content,created_ms
 FROM command_checkpoints WHERE challenge_id=? ORDER BY created_ms DESC,id DESC LIMIT ?`, challengeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CommandCheckpoint{}
	for rows.Next() {
		var c CommandCheckpoint
		if err := rows.Scan(&c.ID, &c.ChallengeID, &c.SessionID, &c.Version, &c.Content, &c.CreatedMS); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (p *Project) CommandCheckpointSummary(challengeID string) (CommandCheckpointSummary, error) {
	if err := p.ensureExecutionState(); err != nil {
		return CommandCheckpointSummary{}, err
	}
	var out CommandCheckpointSummary
	if err := p.DB.QueryRow(`SELECT count(*) FROM command_checkpoints WHERE challenge_id=?`,
		challengeID).Scan(&out.Count); err != nil {
		return CommandCheckpointSummary{}, err
	}
	if out.Count == 0 {
		return out, nil
	}
	err := p.DB.QueryRow(`SELECT id,session_id,version,created_ms
 FROM command_checkpoints WHERE challenge_id=? ORDER BY created_ms DESC,id DESC LIMIT 1`, challengeID).
		Scan(&out.LatestID, &out.CommandSessionID, &out.Version, &out.CreatedMS)
	return out, err
}

func (p *Project) CreateSolverAssignment(challengeID, solverSessionID, parentSessionID string, version int, mode string) (SolverAssignment, error) {
	if err := p.ensureExecutionState(); err != nil {
		return SolverAssignment{}, err
	}
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = "parallel"
	}
	if mode != "parallel" && mode != "exclusive" {
		return SolverAssignment{}, errors.New("solver execution mode must be parallel or exclusive")
	}
	a := SolverAssignment{ID: uuid.NewString(), ChallengeID: challengeID, SessionID: solverSessionID,
		ParentSessionID: parentSessionID, Version: version, Mode: mode, State: "queued", CreatedMS: time.Now().UnixMilli()}
	_, err := p.DB.Exec(`INSERT INTO solver_assignments
 (id,challenge_id,solver_session_id,parent_session_id,version,execution_mode,state,created_ms)
 VALUES(?,?,?,?,?,?,?,?)`, a.ID, a.ChallengeID, a.SessionID, a.ParentSessionID, a.Version, a.Mode, a.State, a.CreatedMS)
	return a, err
}

func (p *Project) SolverAssignmentBySession(sessionID string) (SolverAssignment, error) {
	if err := p.ensureExecutionState(); err != nil {
		return SolverAssignment{}, err
	}
	var a SolverAssignment
	err := p.DB.QueryRow(`SELECT id,challenge_id,solver_session_id,parent_session_id,version,execution_mode,state,created_ms,finished_ms
 FROM solver_assignments WHERE solver_session_id=?`, sessionID).
		Scan(&a.ID, &a.ChallengeID, &a.SessionID, &a.ParentSessionID, &a.Version, &a.Mode, &a.State, &a.CreatedMS, &a.FinishedMS)
	return a, err
}

func (p *Project) SolverAssignments(challengeID string) ([]SolverAssignment, error) {
	if err := p.ensureExecutionState(); err != nil {
		return nil, err
	}
	rows, err := p.DB.Query(`SELECT id,challenge_id,solver_session_id,parent_session_id,version,execution_mode,state,created_ms,finished_ms
 FROM solver_assignments WHERE challenge_id=? ORDER BY created_ms,id`, challengeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SolverAssignment{}
	for rows.Next() {
		var a SolverAssignment
		if err := rows.Scan(&a.ID, &a.ChallengeID, &a.SessionID, &a.ParentSessionID,
			&a.Version, &a.Mode, &a.State, &a.CreatedMS, &a.FinishedMS); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (p *Project) SetSolverAssignmentState(sessionID, state string) error {
	if err := p.ensureExecutionState(); err != nil {
		return err
	}
	state = strings.TrimSpace(state)
	if state != "queued" && state != "running" && state != "completed" && state != "failed" && state != "cancelled" {
		return errors.New("invalid solver assignment state")
	}
	var finished int64
	if state == "completed" || state == "failed" || state == "cancelled" {
		finished = time.Now().UnixMilli()
	}
	_, err := p.DB.Exec(`UPDATE solver_assignments SET state=?,finished_ms=? WHERE solver_session_id=?`,
		state, finished, sessionID)
	return err
}

// QueueSolverAssignment restores an assignment to queued when a new follow-up
// turn is appended after a previous terminal turn.
func (p *Project) QueueSolverAssignment(sessionID string) error {
	if err := p.ensureExecutionState(); err != nil {
		return err
	}
	_, err := p.DB.Exec(`UPDATE solver_assignments SET state='queued',finished_ms=0
 WHERE solver_session_id=? AND state NOT IN ('queued','running')`, sessionID)
	return err
}

// HasQueuedExclusiveAssignment reports whether a challenge has entered a
// single-writer phase. Existing parallel turns may finish, but the scheduler
// stops starting new parallel Solver turns until the exclusive assignment ends.
func (p *Project) HasQueuedExclusiveAssignment(challengeID string) (bool, error) {
	owner, err := p.ActiveExclusiveAssignment(challengeID)
	return owner != "", err
}

// ActiveExclusiveAssignment returns the unique Solver session that currently
// owns, or is first queued for, a challenge-wide exclusive window.
func (p *Project) ActiveExclusiveAssignment(challengeID string) (string, error) {
	if err := p.ensureExecutionState(); err != nil {
		return "", err
	}
	var session string
	err := p.DB.QueryRow(`SELECT a.solver_session_id
 FROM solver_assignments a
 WHERE a.challenge_id=? AND a.execution_mode='exclusive'
   AND a.state IN ('queued','running')
 ORDER BY a.created_ms,a.id LIMIT 1`, challengeID).Scan(&session)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return session, err
}
