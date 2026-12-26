package service

import (
	"database/sql"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Autumn-27/artex/internal/project"
)

// History is refreshed periodically; don't transfer or parse an unbounded
// report on every refresh. The original file is never truncated.
const writeupPreviewBytes = 256 << 10

// A filename or a completed turn alone does not identify the publisher.
// The artifact, session, source revision and current delivery must agree.
const publishedArtifact = `SELECT a.id,a.challenge_id,a.version
 FROM artifacts a
 JOIN sessions s ON s.id=a.session_id AND s.challenge_id=a.challenge_id AND s.version=a.version
 JOIN writeup_sessions w ON w.session_id=s.id AND w.version=s.version
 JOIN challenges c ON c.id=a.challenge_id AND c.version=a.version
 JOIN current_flags f ON f.id=w.flag_id AND f.challenge_id=c.id AND f.status<>'REJECTED'
 WHERE s.id=? AND s.role='writeup' AND a.path='writeup.md'
 ORDER BY a.rowid DESC LIMIT 1`

func withPublishedWriteup(p *project.Project, session string, rows []HistoryEntry) ([]HistoryEntry, error) {
	var artifact, challenge string
	var version int
	err := p.DB.QueryRow(publishedArtifact, session).Scan(&artifact, &challenge, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return rows, nil
	}
	if err != nil {
		return nil, err
	}
	path, err := p.CurrentWriteup(challenge)
	if err != nil || path == "" {
		return rows, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return rows, nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return rows, nil
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) {
		return rows, nil
	}
	b, err := io.ReadAll(io.LimitReader(f, writeupPreviewBytes+1))
	if err != nil || len(b) == 0 {
		return rows, nil
	}

	// A replacement can change the owner of writeup.md between checking the
	// publication and opening it. Never attach another session's snapshot.
	var latest, id string
	var latestVersion int
	err = p.DB.QueryRow(publishedArtifact, session).Scan(&latest, &id, &latestVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return rows, nil
	}
	if err != nil {
		return nil, err
	}
	if latest != artifact || id != challenge || latestVersion != version {
		return rows, nil
	}

	cut := len(b) > writeupPreviewBytes
	if cut {
		n := writeupPreviewBytes
		for n > 0 && !utf8.RuneStart(b[n]) {
			n--
		}
		b = b[:n]
	}
	if !utf8.Valid(b) {
		return rows, nil
	}
	body := string(b)
	if strings.TrimSpace(body) == "" {
		return rows, nil
	}
	var packageID string
	// A package must match the exact publication currently owning writeup.md.
	// Old archives stay on disk but never receive a fresh download entry.
	if err = p.DB.QueryRow(`SELECT id FROM artifacts
 WHERE session_id=? AND challenge_id=? AND version=? AND path=?
 ORDER BY rowid DESC LIMIT 1`, session, challenge, version, "writeup-"+artifact+".zip").Scan(&packageID); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		packageID = ""
	}
	// Keep status messages intact, including a later failed revision.
	at := len(rows)
	var turnID int64
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if row.Position != 1 || row.Label != "Writeup" {
			continue
		}
		if !cut && strings.TrimSpace(row.Text) == strings.TrimSpace(body) {
			if packageID != "" {
				rows[i].ActionKind = project.ActionDownloadArtifact
				rows[i].ActionTargetID = packageID
			}
			return rows, nil
		}
		if turnID == 0 {
			turnID = row.ID
			at = i + 1
		}
	}
	published := HistoryEntry{ID: turnID, Position: 6, Label: "Writeup · 已发布", Text: body}
	if packageID != "" {
		published.ActionKind = project.ActionDownloadArtifact
		published.ActionTargetID = packageID
	}
	extra := []HistoryEntry{published}
	if cut {
		extra = append(extra, HistoryEntry{ID: turnID, Position: 6, Label: "系统", Text: "报告较长，仅展示前 256 KiB。完整内容保存在本题 writeup.md。"})
	}
	return slices.Insert(rows, at, extra...), nil
}
