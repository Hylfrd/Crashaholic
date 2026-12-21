package runtime

import (
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
)

// A crash cannot tell us the exact end of a call. Do not count time spent
// offline as execution time. Normal cancellation records the actual end.
const activitySchema = `
CREATE TABLE IF NOT EXISTS tool_activity(
 id INTEGER PRIMARY KEY, turn_id INTEGER NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
 name TEXT NOT NULL, status TEXT NOT NULL, summary TEXT NOT NULL DEFAULT '',
 started_ms INTEGER NOT NULL, ended_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS activity_turn ON tool_activity(turn_id,id);
CREATE INDEX IF NOT EXISTS progress_events ON events(id) WHERE kind='progress';
UPDATE tool_activity SET status='interrupted',summary='后台中断，结束时间未知',ended_ms=started_ms WHERE status='running';
`

type pendingTool struct {
	callID, name string
	row          int64
}

var activityName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

func (r *Runtime) recordTool(s project.Session, p *livePreview, a agent.ToolActivity) error {
	if !activityName.MatchString(a.Name) || agent.RedactResearchText(a.Name) != a.Name {
		a.Name = "unknown_tool"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now().UnixMilli()
	if a.Status == "running" {
		res, err := r.P.DB.Exec("INSERT INTO tool_activity(turn_id,name,status,started_ms,summary) VALUES(?,?,'running',?,?)", p.id, a.Name, now, a.Summary)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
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
	// never leave memory. Legacy runners without IDs use FIFO per tool name.
	i := slices.IndexFunc(p.pending, func(v pendingTool) bool {
		return v.callID == a.CallID && (a.CallID != "" || a.Name == v.name)
	})
	if i < 0 {
		return nil
	}
	v := p.pending[i]
	var summary string
	switch a.Status {
	case "completed":
		summary = "调用完成"
		if a.Summary != "" {
			summary = a.Summary
		} else if a.TextBytes > 0 {
			summary = fmt.Sprintf("返回 %d 字节文本", a.TextBytes)
		}
	case "failed":
		summary = "工具返回错误"
	case "interrupted":
		summary = "执行中断"
	default:
		return nil
	}
	if _, err := r.P.DB.Exec("UPDATE tool_activity SET status=?,summary=CASE WHEN summary='' THEN ? ELSE summary || ' · ' || ? END,ended_ms=max(started_ms,?) WHERE id=?", a.Status, summary, summary, now, v.row); err != nil {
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
	_, err := r.P.DB.Exec("UPDATE tool_activity SET status='interrupted',summary='本轮结束，未收到结果',ended_ms=max(started_ms,?) WHERE turn_id=? AND status='running'", time.Now().UnixMilli(), p.id)
	p.pending = nil
	p.tool = ""
	p.version++
	return err
}
