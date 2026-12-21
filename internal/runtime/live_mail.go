package runtime

import (
	"context"
	"strings"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
)

// Keep user messages, uploads, assignments and platform operations as
// separate turns. A non-message at the head is a barrier, not a filter.
func (r *Runtime) turnInbox(s project.Session, q pendingTurn) *agent.TurnInbox {
	// Main's interactive turns can hold user-only project tools. Do not mix
	// internal requests into those turns or automated receipt reviews.
	if s.Role == "main" && (strings.HasPrefix(q.key, "user:") || strings.HasPrefix(q.key, "upload:") || strings.HasPrefix(q.key, "review:")) {
		return nil
	}
	return &agent.TurnInbox{
		Peek: func(ctx context.Context, after int64) []agent.TurnMessage {
			rows, err := r.P.DB.QueryContext(ctx, `SELECT id,coalesce(request_key,''),message FROM turns
 WHERE session_id=? AND status='queued' AND id>? ORDER BY id LIMIT 8`, s.ID, max(after, q.id))
			if err != nil {
				return nil
			}
			defer rows.Close()
			var batch []agent.TurnMessage
			left := 16 << 10
			for rows.Next() {
				var v agent.TurnMessage
				var key string
				if rows.Scan(&v.ID, &key, &v.Text) != nil {
					return nil
				}
				if (!strings.HasPrefix(key, "peer:") && !strings.HasPrefix(key, "report:") && !strings.HasPrefix(key, "scope:")) || len(v.Text) > left {
					break
				}
				left -= len(v.Text)
				batch = append(batch, v)
			}
			if rows.Err() != nil {
				return nil
			}
			return batch
		},
		Delivered: func(last int64) {
			// No finished_ms: an inline message is not a completed model turn
			// and must not replace the owner's last result or trigger a handoff.
			_, err := r.P.DB.Exec(`UPDATE turns SET status='delivered'
 WHERE session_id=? AND id>? AND id<=? AND status='queued'
 AND (request_key GLOB 'peer:*' OR request_key GLOB 'report:*' OR request_key GLOB 'scope:*')`, s.ID, q.id, last)
			if err != nil {
				r.mainEvent("storage_error", s, err.Error())
			}
		},
	}
}
