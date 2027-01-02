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
	return p.readFlags(flagSelect + " ORDER BY rowid")
}

// CurrentFlags includes the last rejection until a different candidate arrives.
func (p *Project) CurrentFlags() ([]Flag, error) {
	return p.readFlags("SELECT * FROM current_flags ORDER BY challenge_id")
}

// CurrentFlagsFor returns every candidate tied to the challenge's current
// revision. Multiple accepted and in-flight Flags may coexist.
func (p *Project) CurrentFlagsFor(challengeID string) ([]Flag, error) {
	return p.readFlags(`SELECT f.id,coalesce((SELECT fs.session_id FROM flag_sources fs
 WHERE fs.flag_id=f.id AND fs.version=c.version ORDER BY fs.rowid LIMIT 1),''),
 f.challenge_id,f.value,f.status,f.receipt
 FROM challenges c JOIN flags f ON f.challenge_id=c.id
 WHERE c.id=? AND EXISTS(SELECT 1 FROM flag_sources fs WHERE fs.flag_id=f.id AND fs.version=c.version)
 ORDER BY f.rowid`, challengeID)
}

// Only receipts already in flight survive a revision change. These rows
// remain queryable but never drive a new submission, report or handoff.
func (p *Project) DeliveryFlags() ([]Flag, error) {
	return p.readFlags(`SELECT * FROM current_flags UNION ALL
 SELECT * FROM flags WHERE status IN ('SUBMITTING','UNKNOWN')
 AND id NOT IN (SELECT id FROM current_flags) ORDER BY challenge_id`)
}

func (p *Project) readFlags(query string, args ...any) ([]Flag, error) {
	rows, err := p.DB.Query(query, args...)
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
	var version, current int
	if err = tx.QueryRow("SELECT c.id,s.version,c.version FROM sessions s JOIN challenges c ON c.id=s.challenge_id WHERE s.id=? AND s.role IN ('triage','command','solver')", sessionID).Scan(&cid, &version, &current); err != nil {
		return f, false, err
	}
	if version != current {
		return f, false, fmt.Errorf("材料已换版：本会话 v%d，当前 v%d，未登记旧版结果", version, current)
	}
	var conflict bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM flags f WHERE f.challenge_id=? AND f.value=?
 AND NOT EXISTS(SELECT 1 FROM flag_sources fs WHERE fs.flag_id=f.id AND fs.version=?)
 AND (f.status IN ('UNKNOWN','SUBMITTING','RETRYABLE') OR f.status IN ('ACCEPTED','REJECTED','DUPLICATE')))`,
		cid, value, current).Scan(&conflict)
	if err != nil {
		return f, false, err
	}
	if conflict {
		return f, false, errors.New("旧版尚有未决回执或该候选已有历史判定，不能作为新版提交")
	}
	// Different values may coexist for multi-Flag challenges. Deduplication is
	// by value, while Runtime's submit_flag state machine protects side effects.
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
	return p.RecordReceipt(id, status, receipt, "", nil)
}

// ReceiptPolicy describes the two receipt-transition choices owned by the
// application runtime. The project ledger applies them without knowing a
// project mode.
type ReceiptPolicy struct {
	AnyCurrentSource   bool
	DeliveredMaySubmit bool
}

// A controlled call already owns its candidate. A native call must establish
// ownership before accepting a verdict, in the same transaction as the write.
func (p *Project) RecordReceipt(id, status, receipt, ref string, nativeArgs map[string]bool) error {
	return p.RecordReceiptWithPolicy(id, status, receipt, ref, nativeArgs, ReceiptPolicy{DeliveredMaySubmit: true})
}

func (p *Project) RecordReceiptWithPolicy(id, status, receipt, ref string, nativeArgs map[string]bool, policy ReceiptPolicy) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	tx, err := p.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	f, err := readFlag(tx.QueryRow(flagSelect+" WHERE id=?", id))
	if err != nil {
		return err
	}
	var current bool
	if policy.AnyCurrentSource {
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM flag_sources fs JOIN challenges c ON c.id=?
 WHERE fs.flag_id=? AND fs.version=c.version)`, f.ChallengeID, id).Scan(&current)
	} else {
		err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM current_flags WHERE id=?)", id).Scan(&current)
	}
	if err != nil {
		return err
	}
	if !current && f.Status != "SUBMITTING" && f.Status != "UNKNOWN" {
		return errors.New("candidate is not current for this revision")
	}
	if ref != "" {
		if nativeArgs != nil && f.Status == "SUBMITTING" {
			return errors.New("候选提交中，请等待原调用返回")
		}
		if err = claimReceipt(tx, f, ref, nativeArgs); err != nil {
			return err
		}
		if f.Status == status && receipt == f.Receipt {
			return tx.Commit()
		}
	}
	// The notification and recovery loop can both acknowledge a local
	// delivery. They must not enqueue another event or overwrite its receipt.
	if status == "DELIVERED" && f.Status == status {
		return nil
	}
	valid := false
	switch status {
	case "DELIVERED":
		valid = f.Status == "FOUND"
	case "SUBMITTING":
		valid = f.Status == "FOUND" || f.Status == "ERROR" || f.Status == "RETRYABLE" ||
			(policy.DeliveredMaySubmit && f.Status == "DELIVERED")
	case "ACCEPTED", "REJECTED", "RETRYABLE", "DUPLICATE", "ERROR":
		valid = f.Status == "SUBMITTING" || f.Status == "DELIVERED" || f.Status == "UNKNOWN" || f.Status == "FOUND"
	case "UNKNOWN":
		valid = f.Status == "SUBMITTING" || nativeArgs != nil && (f.Status == "FOUND" || f.Status == "DELIVERED")
	}
	if !valid {
		return fmt.Errorf("invalid flag transition %s to %s", f.Status, status)
	}
	if _, err = tx.Exec("UPDATE flags SET status=?,receipt=? WHERE id=?", status, receipt, id); err != nil {
		return err
	}
	kind := "flag_" + strings.ToLower(status)
	if !current {
		kind = "historical_receipt"
	}
	if err = emit(tx, kind, f.ChallengeID, f.SessionID, id); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil || status != "REJECTED" || !current {
		return err
	}
	// A filesystem failure must never roll back a platform receipt.
	c, err := p.Challenge(f.ChallengeID)
	if err != nil {
		return err
	}
	return p.archiveWriteup(c)
}

func claimReceipt(tx *sql.Tx, f Flag, ref string, args map[string]bool) error {
	var owner string
	err := tx.QueryRow("SELECT flag_id FROM receipt_owners WHERE observation_ref=?", ref).Scan(&owner)
	if err == nil {
		if owner != f.ID {
			return errors.New("该回执已归属其他候选")
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if args != nil {
		if !args[f.Value] {
			return errors.New("该候选值没有出现在调用参数中")
		}
		// An unbound MCP method may legitimately take only a value. If
		// multiple candidates share it, require a unique external ID too.
		rows, err := tx.Query(`SELECT c.external_id,c.id=?,EXISTS(SELECT 1 FROM flags WHERE challenge_id=c.id AND value=?)
 FROM challenges c WHERE c.source=(SELECT source FROM challenges WHERE id=?) AND c.external_id!=''`, f.ChallengeID, f.Value, f.ChallengeID)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ambiguous, target bool
		for rows.Next() {
			var external string
			var own, same bool
			if err = rows.Scan(&external, &own, &same); err != nil {
				return err
			}
			ambiguous = ambiguous || same && !own
			if args[external] && external != f.Value {
				if !own {
					return errors.New("调用参数包含其他题号，无法确认本题")
				}
				target = true
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if ambiguous && !target {
			return errors.New("同平台有多个同值候选，调用参数无法唯一确认本题")
		}
	}
	_, err = tx.Exec("INSERT INTO receipt_owners VALUES(?,?)", ref, f.ID)
	return err
}

// If the process was lost between send and response the outcome is uncertain.
// Never automatically turn a pending submission back into a fresh one.
func (p *Project) recoverFlags() error {
	flags, err := p.DeliveryFlags()
	if err != nil {
		return err
	}
	for _, f := range flags {
		if f.Status == "SUBMITTING" {
			if err = p.SetFlagStatus(f.ID, "UNKNOWN", `{"status":"unknown","unresolved":"提交中断，未收到平台回执，请核对平台记录，勿重复提交"}`); err != nil {
				return err
			}
		}
	}
	return nil
}

// Publish takes a snapshot inside the solver's own work tree. The returned path
// is relative to SharedDir; later modifications never change the published copy.
func (p *Project) Publish(sessionID, path string) (string, error) {
	rel, _, err := p.PublishWithID(sessionID, path)
	return rel, err
}

// PublishWithID returns both the shared snapshot path and the durable artifact
// identity. Runtime tools use the identity for structured, validated links.
func (p *Project) PublishWithID(sessionID, path string) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !filepath.IsLocal(path) || !validLeaf(filepath.Base(path)) {
		return "", "", errors.New("expected a relative artifact path")
	}
	s, err := p.Session(sessionID)
	if err != nil {
		return "", "", err
	}
	if s.ChallengeID == "" {
		return "", "", errors.New("no challenge workspace")
	}
	if err = realDir(s.WorkDir); err != nil {
		return "", "", err
	}
	root, err := os.OpenRoot(s.WorkDir)
	if err != nil {
		return "", "", err
	}
	defer root.Close()
	info, err := root.Lstat(path)
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", errors.New("expected a regular file")
	}
	file, err := root.Open(path)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	if err = realDir(s.SharedDir); err != nil {
		return "", "", err
	}
	dir := filepath.Join(s.SharedDir, s.ID)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", "", err
	}
	if err = realDir(dir); err != nil {
		return "", "", err
	}
	id := uuid.NewString()
	if err = os.Mkdir(filepath.Join(dir, id), 0700); err != nil {
		return "", "", err
	}
	rel := filepath.ToSlash(filepath.Join(s.ID, id, filepath.Base(path)))
	err = p.publishArtifact(s, id, rel, filepath.Join(s.SharedDir, rel), file, "artifact_shared")
	if err != nil {
		return "", "", err
	}
	return rel, id, nil
}

// NewWriteup binds a writer to one specific candidate and source revision.
// Refreshing a session later must never grant it a new publication target.
func (p *Project) NewWriteup(flagID string) (Session, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f, err := readFlag(p.DB.QueryRow("SELECT * FROM current_flags WHERE id=? AND status<>'REJECTED'", flagID))
	if err != nil {
		return Session{}, err
	}
	c, err := p.Challenge(f.ChallengeID)
	if err != nil {
		return Session{}, err
	}
	tx, err := p.DB.Begin()
	if err != nil {
		return Session{}, err
	}
	defer tx.Rollback()
	s, err := p.insertSession(tx, Session{ID: "writeup-" + uuid.NewString(), Role: "writeup", ParentID: f.SessionID, ChallengeID: c.ID, Version: c.Version}, filepath.Base(c.Dir))
	if err != nil {
		return Session{}, err
	}
	if _, err = tx.Exec("INSERT INTO writeup_sessions(session_id,flag_id,version) VALUES(?,?,?)", s.ID, flagID, s.Version); err != nil {
		return Session{}, err
	}
	return s, tx.Commit()
}

// CurrentWriteup ignores stale events even if a crash left an old file on disk.
func (p *Project) CurrentWriteup(challengeID string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ready bool
	err := p.DB.QueryRow(`SELECT EXISTS(
 SELECT 1 FROM artifacts a
 JOIN writeup_sessions w ON w.session_id=a.session_id AND w.version=a.version
 JOIN current_flags f ON f.id=w.flag_id AND f.status<>'REJECTED'
 JOIN challenges c ON c.id=a.challenge_id AND c.version=w.version
 WHERE c.id=? AND a.path='writeup.md')`, challengeID).Scan(&ready)
	if err != nil || !ready {
		return "", err
	}
	c, err := p.Challenge(challengeID)
	if err != nil {
		return "", err
	}
	path := filepath.Join(c.Dir, "writeup.md")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("invalid writeup file")
	}
	return path, nil
}

// Keep drafts next to the final report. Only move files published by this
// project. The caller holds p.mu, so a new publication cannot race the move.
func (p *Project) archiveWriteup(c Challenge) error {
	var id string
	err := p.DB.QueryRow("SELECT id FROM artifacts WHERE challenge_id=? AND path='writeup.md' ORDER BY rowid DESC LIMIT 1", c.ID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	path := filepath.Join(c.Dir, "writeup.md")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("invalid writeup file")
	}
	name := "writeup-" + uuid.NewString() + ".md"
	if err := os.Rename(path, filepath.Join(c.Dir, name)); err != nil {
		return err
	}
	_, err = p.DB.Exec("UPDATE artifacts SET path=? WHERE id=?", name, id)
	return err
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
	var current string
	err = p.DB.QueryRow(`SELECT w.session_id FROM writeup_sessions w
 JOIN current_flags f ON w.flag_id=f.id WHERE f.challenge_id=? AND f.status<>'REJECTED'
 AND w.version=? ORDER BY w.rowid DESC LIMIT 1`, c.ID, c.Version).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if current != s.ID {
		return errors.New("writeup session no longer owns the current candidate and revision")
	}
	if err = realDir(c.Dir); err != nil {
		return err
	}
	publication := uuid.NewString()
	text, assets, err := copyWriteupScreenshots(c, s, text, publication)
	if err != nil {
		return err
	}
	if err = p.archiveWriteup(c); err != nil {
		return err
	}
	dst := filepath.Join(c.Dir, "writeup.md")
	if err = p.publishArtifact(s, publication, "writeup.md", dst, strings.NewReader(text), "writeup_ready"); err != nil {
		return err
	}
	// The package is built from exactly the snapshot that was just published.
	// A later edit or republish never mutates this archive.
	zipRel := writeupArchiveName(publication)
	_, err = p.publishWriteupArchive(c, s, publication, zipRel, []byte(text), assets)
	return err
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
