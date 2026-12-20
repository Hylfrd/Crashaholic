package project

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

type writer interface {
	Exec(string, ...any) (sql.Result, error)
}

func emit(db writer, kind, challengeID, sessionID, detail string) error {
	_, err := db.Exec("INSERT INTO events(created_ms,kind,challenge_id,session_id,detail) VALUES(?,?,?,?,?)", time.Now().UnixMilli(), kind, challengeID, sessionID, detail)
	return err
}
func (p *Project) Emit(kind, challengeID, sessionID, detail string) error {
	return emit(p.DB, kind, challengeID, sessionID, detail)
}
func (p *Project) Events(after int64) ([]Event, error) {
	rows, err := p.DB.Query("SELECT id,created_ms,kind,challenge_id,session_id,detail FROM events WHERE id>? ORDER BY id", after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err = rows.Scan(&e.ID, &e.CreatedMS, &e.Kind, &e.ChallengeID, &e.SessionID, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

const flagSelect = "SELECT id,session_id,challenge_id,value,status,receipt FROM flags"

func readFlag(row scanner) (Flag, error) {
	var f Flag
	err := row.Scan(&f.ID, &f.SessionID, &f.ChallengeID, &f.Value, &f.Status, &f.Receipt)
	return f, err
}
func (p *Project) Flags() ([]Flag, error) {
	rows, err := p.DB.Query(flagSelect + " ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Flag{}
	for rows.Next() {
		f, err := readFlag(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Record the first event and every provenance link in the same transaction.
// Concurrent solvers reporting the same value generate only one delivery.
func (p *Project) ReportFlag(sessionID, value string) (Flag, bool, error) {
	var f Flag
	value = strings.TrimSpace(value)
	if value == "" {
		return f, false, errors.New("empty flag")
	}
	tx, err := p.DB.Begin()
	if err != nil {
		return f, false, err
	}
	defer tx.Rollback()
	var cid string
	var version int
	if err = tx.QueryRow("SELECT challenge_id,version FROM sessions WHERE id=? AND challenge_id IS NOT NULL", sessionID).Scan(&cid, &version); err != nil {
		return f, false, err
	}
	res, err := tx.Exec("INSERT INTO flags(id,session_id,challenge_id,value) VALUES(?,?,?,?) ON CONFLICT(challenge_id,value) DO NOTHING", uuid.NewString(), sessionID, cid, value)
	if err != nil {
		return f, false, err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return f, false, err
	}
	f, err = readFlag(tx.QueryRow(flagSelect+" WHERE challenge_id=? AND value=?", cid, value))
	if err != nil {
		return f, false, err
	}
	if _, err = tx.Exec("INSERT OR IGNORE INTO flag_sources VALUES(?,?,?)", f.ID, sessionID, version); err != nil {
		return f, false, err
	}
	if count == 1 {
		if err = emit(tx, "flag_found", cid, sessionID, value); err != nil {
			return f, false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return f, false, err
	}
	return f, count == 1, nil
}

func (p *Project) SetFlagStatus(id, status, receipt string) error {
	tx, err := p.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	f, err := readFlag(tx.QueryRow(flagSelect+" WHERE id=?", id))
	if err != nil {
		return err
	}
	// The notification and recovery loop can both acknowledge a local
	// delivery. They must not enqueue another event or overwrite its receipt.
	if status == "DELIVERED" && f.Status == status {
		return nil
	}
	valid := false
	switch status {
	case "DELIVERED", "SUBMITTING":
		valid = f.Status == "FOUND"
	case "ACCEPTED", "REJECTED":
		valid = f.Status == "SUBMITTING" || f.Status == "DELIVERED" || f.Status == "UNKNOWN" || f.Status == "FOUND"
	case "UNKNOWN":
		valid = f.Status == "SUBMITTING"
	}
	if !valid {
		return fmt.Errorf("invalid flag transition %s to %s", f.Status, status)
	}
	if _, err = tx.Exec("UPDATE flags SET status=?,receipt=? WHERE id=?", status, receipt, id); err != nil {
		return err
	}
	if err = emit(tx, "flag_"+strings.ToLower(status), f.ChallengeID, f.SessionID, id); err != nil {
		return err
	}
	return tx.Commit()
}

// If the process was lost between send and response the outcome is uncertain.
// Never automatically turn a pending submission back into a fresh one.
func (p *Project) recoverFlags() error {
	flags, err := p.Flags()
	if err != nil {
		return err
	}
	for _, f := range flags {
		if f.Status == "SUBMITTING" {
			if err = p.SetFlagStatus(f.ID, "UNKNOWN", "submission interrupted before receipt"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Publish takes a snapshot inside the solver's own work tree. The returned path
// is relative to SharedDir; later modifications never change the published copy.
func (p *Project) Publish(sessionID, path string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !filepath.IsLocal(path) || !validLeaf(filepath.Base(path)) {
		return "", errors.New("expected a relative artifact path")
	}
	s, err := p.Session(sessionID)
	if err != nil {
		return "", err
	}
	if s.ChallengeID == "" {
		return "", errors.New("no challenge workspace")
	}
	if err = realDir(s.WorkDir); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(s.WorkDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected a regular file")
	}
	file, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if err = realDir(s.SharedDir); err != nil {
		return "", err
	}
	dir := filepath.Join(s.SharedDir, s.ID)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if err = realDir(dir); err != nil {
		return "", err
	}
	id := uuid.NewString()
	if err = os.Mkdir(filepath.Join(dir, id), 0700); err != nil {
		return "", err
	}
	rel := filepath.Join(s.ID, id, filepath.Base(path))
	err = p.publishArtifact(s, id, rel, filepath.Join(s.SharedDir, rel), file, "artifact_shared")
	return rel, err
}

func (p *Project) PublishWriteup(sessionID, text string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, err := p.Session(sessionID)
	if err != nil {
		return err
	}
	if s.Role != "writeup" || strings.TrimSpace(text) == "" {
		return errors.New("writeup session and non-empty content required")
	}
	c, err := p.Challenge(s.ChallengeID)
	if err != nil {
		return err
	}
	if s.Version != c.Version {
		return errors.New("challenge changed since writeup began")
	}
	if err = realDir(c.Dir); err != nil {
		return err
	}
	dst := filepath.Join(c.Dir, "writeup.md")
	return p.publishArtifact(s, uuid.NewString(), "writeup.md", dst, strings.NewReader(text), "writeup_ready")
}

func (p *Project) publishArtifact(s Session, id, rel, dst string, src io.Reader, kind string) error {
	out, err := os.CreateTemp(filepath.Dir(dst), ".publish-")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	_, copyErr := io.Copy(out, src)
	if err = errors.Join(copyErr, out.Sync(), out.Close()); err != nil {
		return err
	}
	tx, err := p.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT INTO artifacts VALUES(?,?,?,?,?)", id, s.ID, s.ChallengeID, s.Version, rel); err != nil {
		return err
	}
	detail := rel
	if kind == "writeup_ready" {
		detail = dst
	}
	if err = emit(tx, kind, s.ChallengeID, s.ID, detail); err != nil {
		return err
	}
	if err = os.Rename(out.Name(), dst); err != nil {
		return err
	}
	return tx.Commit()
}
