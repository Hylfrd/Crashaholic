package project

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// A session always sees the version it started on, until RefreshSource.
func (p *Project) paths(s *Session, folder string) error {
	if !validLeaf(s.ID) {
		return errors.New("invalid session key")
	}
	s.TranscriptDir = filepath.Join(p.Dir, "session")
	if s.Role == "main" {
		s.WorkDir = filepath.Join(s.TranscriptDir, ".main-work")
		return nil
	}
	if !validLeaf(folder) {
		return errors.New("invalid challenge key")
	}
	base := filepath.Join(p.Dir, "conversation", folder)
	s.TranscriptDir = filepath.Join(s.TranscriptDir, folder)
	s.SourceDir = sourceDir(base, s.Version)
	s.WorkDir = filepath.Join(base, "work", s.ID)
	s.SharedDir = filepath.Join(base, "work", "shared")
	return nil
}

func (p *Project) insertSession(tx *sql.Tx, s Session, folder string) (Session, error) {
	if err := p.paths(&s, folder); err != nil {
		return s, err
	}
	if err := p.checkDirs(s.TranscriptDir); err != nil {
		return s, err
	}
	if err := p.checkDirs(filepath.Dir(s.WorkDir)); err != nil {
		return s, err
	}
	if err := os.Mkdir(s.WorkDir, 0700); err != nil {
		return s, err
	}
	path := filepath.Join(s.TranscriptDir, s.ID+".jsonl")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return s, err
	}
	if err = file.Close(); err != nil {
		return s, err
	}
	_, err = tx.Exec("INSERT INTO sessions VALUES(?,?,NULLIF(?,''),NULLIF(?,''),?)", s.ID, s.Role, s.ParentID, s.ChallengeID, s.Version)
	if err != nil {
		return s, err
	}
	return s, emit(tx, "session_created", s.ChallengeID, s.ID, s.Role)
}

func (p *Project) NewSession(challengeID, parentID, role string) (Session, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch role {
	case "triage", "command", "solver", "writeup":
	default:
		return Session{}, fmt.Errorf("invalid session role %q", role)
	}
	c, err := p.Challenge(challengeID)
	if err != nil {
		return Session{}, err
	}
	if parentID != "" && parentID != p.Info.MainID {
		parent, err := p.Session(parentID)
		if err != nil {
			return Session{}, err
		}
		if parent.ChallengeID != challengeID {
			return Session{}, errors.New("parent belongs to another challenge")
		}
	}
	tx, err := p.DB.Begin()
	if err != nil {
		return Session{}, err
	}
	defer tx.Rollback()
	s, err := p.insertSession(tx, Session{ID: role + "-" + uuid.NewString(), ChallengeID: challengeID, ParentID: parentID, Role: role, Version: c.Version}, filepath.Base(c.Dir))
	if err != nil {
		return Session{}, err
	}
	return s, tx.Commit()
}

// EnsureHelperSession returns the one shared advisory session for a challenge
// and helper role. Its requester is recorded per invocation, not in ParentID.
func (p *Project) EnsureHelperSession(challengeID, role string) (Session, error) {
	if role != "gpt_helper" && role != "gemini_helper" {
		return Session{}, fmt.Errorf("invalid helper role %q", role)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var id string
	err := p.DB.QueryRow("SELECT id FROM sessions WHERE challenge_id=? AND role=?", challengeID, role).Scan(&id)
	if err == nil {
		return p.Session(id)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Session{}, err
	}
	c, err := p.Challenge(challengeID)
	if err != nil {
		return Session{}, err
	}
	tx, err := p.DB.Begin()
	if err != nil {
		return Session{}, err
	}
	defer tx.Rollback()
	s, err := p.insertSession(tx, Session{
		ID: role + "-" + uuid.NewString(), ChallengeID: challengeID, Role: role, Version: c.Version,
	}, filepath.Base(c.Dir))
	if err != nil {
		return Session{}, err
	}
	return s, tx.Commit()
}

const sessionSelect = `SELECT s.id,s.role,COALESCE(s.parent_id,''),COALESCE(s.challenge_id,''),s.version,COALESCE(c.folder,'')
FROM sessions s LEFT JOIN challenges c ON c.id=s.challenge_id`

func (p *Project) readSession(row scanner) (Session, error) {
	var s Session
	var folder string
	if err := row.Scan(&s.ID, &s.Role, &s.ParentID, &s.ChallengeID, &s.Version, &folder); err != nil {
		return s, err
	}
	if err := p.paths(&s, folder); err != nil {
		return s, err
	}
	for _, path := range []string{s.WorkDir, s.TranscriptDir, s.SharedDir, s.SourceDir} {
		if path != "" {
			if err := p.checkDirs(path); err != nil {
				return s, err
			}
		}
	}
	fi, err := os.Lstat(filepath.Join(s.TranscriptDir, s.ID+".jsonl"))
	if err != nil {
		return s, err
	}
	if !fi.Mode().IsRegular() {
		return s, errors.New("unexpected session transcript file")
	}
	return s, nil
}
func (p *Project) Session(id string) (Session, error) {
	return p.readSession(p.DB.QueryRow(sessionSelect+" WHERE s.id=?", id))
}
func (p *Project) Sessions(challengeID string) ([]Session, error) {
	rows, err := p.DB.Query(sessionSelect+" WHERE ?='' OR s.challenge_id=? ORDER BY s.rowid", challengeID, challengeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		s, err := p.readSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SessionAtVersion keeps the shared session identity and transcript while
// returning the immutable source snapshot requested by one helper call.
func (p *Project) SessionAtVersion(s Session, version int) (Session, error) {
	if s.ChallengeID == "" || version < 1 {
		return s, errors.New("helper session version requires a challenge snapshot")
	}
	c, err := p.Challenge(s.ChallengeID)
	if err != nil {
		return s, err
	}
	base := filepath.Join(p.Dir, "conversation", filepath.Base(c.Dir))
	s.Version = version
	s.SourceDir = sourceDir(base, version)
	if info, err := os.Stat(s.SourceDir); err != nil || !info.IsDir() {
		if err == nil {
			err = errors.New("source snapshot is not a directory")
		}
		return s, err
	}
	return s, nil
}

func (p *Project) RefreshSource(sessionID string) (Session, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, err := p.Session(sessionID)
	if err != nil {
		return s, err
	}
	c, err := p.Challenge(s.ChallengeID)
	if err != nil || s.Version == c.Version {
		return s, err
	}
	s.Version = c.Version
	s.SourceDir = c.SourceDir
	tx, err := p.DB.Begin()
	if err != nil {
		return s, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE sessions SET version=? WHERE id=?", s.Version, s.ID); err != nil {
		return s, err
	}
	if err = emit(tx, "source_refreshed", c.ID, s.ID, fmt.Sprintf("v%03d", s.Version)); err != nil {
		return s, err
	}
	return s, tx.Commit()
}
