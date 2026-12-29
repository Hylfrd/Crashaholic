package runtime

import (
	"context"
	"strings"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

// The Main user lane follows dispatch priority: older internal notifications
// do not block newer user text, but an upload must keep its own tools/bytes.
// A persisted pre-restart turn must never take over a new user's request.
func (r *Runtime) turnInbox(s project.Session, q pendingTurn) *agent.TurnInbox {
	direct := s.Role == "main" && userTurn(q.key)
	if s.Role == "main" && (strings.HasPrefix(q.key, "review:") || direct && q.id <= r.startupCursor) {
		return nil
	}
	query := `SELECT id,coalesce(request_key,''),message FROM turns
 WHERE session_id=? AND status='queued' AND id>?`
	ack := `UPDATE turns SET status='delivered' WHERE session_id=? AND id>? AND id<=? AND status='queued'`
	if direct {
		query += ` AND (request_key GLOB 'user:*' OR request_key GLOB 'upload:*')`
		ack += ` AND request_key GLOB 'user:*'`
	} else {
		ack += ` AND (request_key GLOB 'peer:*' OR request_key GLOB 'report:*' OR request_key GLOB 'scope:*')`
	}
	query += ` ORDER BY id LIMIT 8`
	return &agent.TurnInbox{
		UserInput: direct,
		Peek: func(ctx context.Context, after int64) []agent.TurnMessage {
			rows, err := r.P.DB.QueryContext(ctx, query, s.ID, max(after, q.id))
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
				accept := strings.HasPrefix(key, "peer:") || strings.HasPrefix(key, "report:") || strings.HasPrefix(key, "scope:")
				if direct {
					accept = strings.HasPrefix(key, "user:")
				}
				if !accept || len(v.Text) > left {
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
			_, err := r.P.DB.Exec(ack, s.ID, q.id, last)
			if err != nil {
				r.mainEvent("storage_error", s, err.Error())
			}
		},
	}
}
