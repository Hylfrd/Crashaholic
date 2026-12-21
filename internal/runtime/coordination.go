package runtime

import (
	"errors"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
)

func (r *Runtime) hasActiveChild(s project.Session) bool {
	var active bool
	err := r.P.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM sessions child
 JOIN challenges c ON c.id=child.challenge_id AND c.version=child.version
 JOIN turns t ON t.session_id=child.id
 WHERE child.challenge_id=? AND child.version=? AND child.parent_id=?
 AND child.role IN ('command','solver') AND t.status IN ('queued','running'))`, s.ChallengeID, s.Version, s.ID).Scan(&active)
	return err == nil && active
}

// A revision must publish a new artifact. A pre-existing report, or a
// successful natural-language response, is not evidence of publication.
func (r *Runtime) publication(s project.Session) (string, error) {
	if s.Role != "writeup" {
		return "", nil
	}
	var id string
	err := r.P.DB.QueryRow(`SELECT coalesce((SELECT a.id FROM artifacts a
 JOIN writeup_sessions w ON w.session_id=a.session_id AND a.version=w.version
 JOIN current_flags f ON f.id=w.flag_id AND f.status!='REJECTED'
 JOIN challenges c ON c.id=f.challenge_id AND c.version=w.version
 WHERE a.session_id=? AND a.path='writeup.md' AND a.version=? LIMIT 1),'')`, s.ID, s.Version).Scan(&id)
	if err != nil || id == "" {
		return "", err
	}
	path, err := r.P.CurrentWriteup(s.ChallengeID)
	if err != nil || path == "" {
		return "", err
	}
	return id, nil
}

// Report writers only receive public, version-bound material. Private
// workspaces, tool logs and raw transcripts are not part of this view.
func (r *Runtime) reportEvidence(s project.Session) (any, error) {
	var verdict string
	err := r.P.DB.QueryRow(`SELECT f.status FROM writeup_sessions w JOIN current_flags f ON f.id=w.flag_id
 JOIN challenges c ON c.id=f.challenge_id AND c.version=w.version
 WHERE w.session_id=? AND w.version=? AND c.id=? AND f.status<>'REJECTED'`, s.ID, s.Version, s.ChallengeID).Scan(&verdict)
	if err != nil {
		return nil, errors.New("无法核对当前材料与候选，请通知 Main")
	}
	rows, err := r.P.DB.Query(`SELECT session_id,replace(path,char(92),'/') FROM artifacts WHERE challenge_id=? AND version=? AND instr(replace(path, char(92),'/'),'/')>0 ORDER BY rowid DESC LIMIT 100`, s.ChallengeID, s.Version)
	if err != nil {
		return nil, err
	}
	var files []map[string]string
	for rows.Next() {
		var owner, path string
		if err = rows.Scan(&owner, &path); err != nil {
			rows.Close()
			return nil, err
		}
		files = append(files, map[string]string{"session_id": owner, "shared_path": path})
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	rows, err = r.P.DB.Query(`SELECT t.session_id,substr(t.result,1,1200) FROM turns t JOIN sessions m ON m.id=t.session_id
 JOIN turn_versions v ON v.turn_id=t.id
 WHERE m.challenge_id=? AND m.role IN ('triage','command','solver') AND v.version=? AND t.status='completed'
 AND t.result<>''
 ORDER BY t.id DESC LIMIT 20`, s.ChallengeID, s.Version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var notes []map[string]string
	for rows.Next() {
		var owner, summary string
		if err = rows.Scan(&owner, &summary); err != nil {
			return nil, err
		}
		notes = append(notes, map[string]string{"session_id": owner, "summary": agent.RedactResearchText(summary)})
	}
	return map[string]any{"source_version": s.Version, "verdict": verdict, "shared": files, "member_summaries": notes}, rows.Err()
}
