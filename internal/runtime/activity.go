package runtime

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

// A crash cannot tell us the exact end of a call. Do not count time spent
// offline as execution time. Normal cancellation records the actual end.
const activitySchema = `
CREATE TABLE IF NOT EXISTS tool_activity(
 id INTEGER PRIMARY KEY, turn_id INTEGER NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
 name TEXT NOT NULL, status TEXT NOT NULL,
 started_ms INTEGER NOT NULL, ended_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS activity_turn ON tool_activity(turn_id,id);
CREATE TABLE IF NOT EXISTS tool_io(
 activity_id INTEGER PRIMARY KEY REFERENCES tool_activity(id) ON DELETE CASCADE,
 instruction TEXT NOT NULL DEFAULT '', result TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS progress_events ON events(id) WHERE kind='progress';
CREATE INDEX IF NOT EXISTS retry_events ON events(session_id,id) WHERE kind='turn_retry';
UPDATE tool_activity SET status='interrupted',ended_ms=started_ms WHERE status='running';
`

type pendingTool struct {
	callID, name string
	row          int64
}

const maxStoredToolDetail = 128 << 10

func toolDetail(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= 32 && r != 127 {
			return r
		}
		return ' '
	}, s)
	if len(s) > maxStoredToolDetail {
		n := maxStoredToolDetail
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n] + "\n…（已截断）"
	}
	return s
}

func (r *Runtime) recordTool(s project.Session, p *livePreview, a agent.ToolActivity) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now().UnixMilli()
	if a.Status == "running" {
		tx, err := r.P.DB.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		res, err := tx.Exec("INSERT INTO tool_activity(turn_id,name,status,started_ms) VALUES(?,?,'running',?)", p.id, a.Name, now)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if detail := toolDetail(a.Instruction); detail != "" {
			if _, err = tx.Exec("INSERT INTO tool_io(activity_id,instruction) VALUES(?,?)", id, detail); err != nil {
				return err
			}
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		p.pending = append(p.pending, pendingTool{a.CallID, a.Name, id})
		if len(p.text) > 0 && p.text[len(p.text)-1] != '\n' {
			p.text = append(p.text, '\n')
		}
		p.tool = a.Name
		p.version++
		return r.mainEvent("tool_use", s, a.Name)
	}
	// Concurrent calls to the same tool can finish out of order. Provider IDs
	// never leave memory. Calls without IDs are matched in order by tool name.
	i := slices.IndexFunc(p.pending, func(v pendingTool) bool {
		return v.callID == a.CallID && (a.CallID != "" || a.Name == v.name)
	})
	if i < 0 {
		return nil
	}
	v := p.pending[i]
	if a.Status != "completed" && a.Status != "failed" && a.Status != "interrupted" {
		return nil
	}
	tx, err := r.P.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE tool_activity SET status=?,ended_ms=max(started_ms,?) WHERE id=?", a.Status, now, v.row); err != nil {
		return err
	}
	if detail := toolDetail(a.Result); detail != "" {
		if _, err = tx.Exec(`INSERT INTO tool_io(activity_id,result) VALUES(?,?)
 ON CONFLICT(activity_id) DO UPDATE SET result=excluded.result`, v.row, detail); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	p.pending = slices.Delete(p.pending, i, i+1)
	p.tool = ""
	if len(p.pending) > 0 {
		p.tool = p.pending[len(p.pending)-1].name
	}
	p.version++
	return r.mainEvent("tool_result", s, v.name)
}

func (r *Runtime) finishTools(p *livePreview) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.pending) == 0 {
		return nil
	}
	_, err := r.P.DB.Exec("UPDATE tool_activity SET status='interrupted',ended_ms=max(started_ms,?) WHERE turn_id=? AND status='running'", time.Now().UnixMilli(), p.id)
	p.pending = nil
	p.tool = ""
	p.version++
	return err
}
