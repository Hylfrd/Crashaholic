package runtime

import (
	"database/sql"
	"errors"

	"github.com/Autumn-27/norma/tool"
)

// All views and acknowledgements must use the same set of events. A high
// water mark cannot represent reading one conversation or an older page.
const inboxKinds = `(kind GLOB 'flag_*' OR kind IN (
    'writeup_ready','mcp_error','delivery_error',
    'challenge_needs_human','challenge_waiting_environment','challenge_stopped',
    'human_help_requested','human_help_answered','human_help_dismissed','human_help_expired',
    'challenge_environment_waiting_user','challenge_environment_queued','challenge_environment_starting',
    'challenge_environment_ready','challenge_environment_released','challenge_environment_start_failed',
    'challenge_discovered',
    'report_result','historical_receipt','child_result','main_message' ,'member_report'))`

const inboxSchema = `
CREATE TABLE IF NOT EXISTS main_inbox_ack(
    event_id INTEGER PRIMARY KEY REFERENCES events(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS inbox_events ON events(id) WHERE ` + inboxKinds + `;
`

func (r *Engine) inboxTools() []tool.CoreTool {
	topic := field{name: "challenge_id", optional: true}
	return []tool.CoreTool{
		spec("inbox", "按最新在前分页查成员回报、交付和平台通知。默认全部，filter=unread 仅未读。读取不改变状态。", []field{
			topic,
			{name: "filter", optional: true, choices: []string{"all", "unread"}},
			{name: "before", min: 1, max: 1<<53 - 1, optional: true, description: "传上页 next_before，不含该编号。"},
			{name: "after", min: 0, max: 1<<53 - 1, optional: true, description: "只查此事件编号之后的增量。"},
			{name: "limit", min: 1, max: 50, optional: true},
		}, r.inboxPage),
		spec("inbox_ack", "仅把已处理的一条收件箱事件标为已读。event_id 为 inbox 返回的 id；可附 challenge_id 校验所属题目。重复确认不影响其他消息。", []field{
			{name: "event_id", min: 1, max: 1<<53 - 1}, topic,
		}, r.ackInbox),
	}
}

func (r *Engine) unreadCount() (int64, error) {
	var n int64
	err := r.P.DB.QueryRow(`SELECT count(*) FROM events LEFT JOIN main_inbox_ack ON event_id=id
        WHERE ` + inboxKinds + ` AND kind<>'flag_progress' AND event_id IS NULL`).Scan(&n)
	return n, err
}

func (r *Engine) inboxPage(a args) (any, error) {
	after, err := pageNumber(a, "after", 0, 0, 1<<53-1)
	if err != nil {
		return nil, err
	}
	query := `SELECT id,json_object('id',id,'time_ms',created_ms,'kind',kind,'challenge_id',challenge_id,
      'session_id',session_id,'detail',substr(detail,1,800),
      'unread',json(CASE WHEN event_id IS NULL THEN 'true' ELSE 'false' END))
      FROM events LEFT JOIN main_inbox_ack ON event_id=id
      WHERE ` + inboxKinds + ` AND kind<>'flag_progress' AND (?='' OR challenge_id=?) AND id>?`
	if a["filter"] == "unread" {
		query += " AND event_id IS NULL"
	}
	return r.feed(a, query+" AND id<?", a["challenge_id"], a["challenge_id"], after)
}

func (r *Engine) ackInbox(a args) (any, error) {
	var id int64
	// Only an existing inbox event can be acknowledged. In particular, an
	// invalid or future event ID must not reserve a read marker.
	err := r.P.DB.QueryRow(`INSERT INTO main_inbox_ack(event_id)
        SELECT id FROM events WHERE `+inboxKinds+` AND kind<>'flag_progress' AND id=? AND (?='' OR challenge_id=?)
        ON CONFLICT(event_id) DO UPDATE SET event_id=excluded.event_id RETURNING event_id`,
		a["event_id"], a["challenge_id"], a["challenge_id"]).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("收件箱中没有与该编号及题号匹配的事件")
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"event_id": id, "unread": false}, nil
}
