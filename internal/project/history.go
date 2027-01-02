package project

import "context"

const (
	// History actions are derived from durable records, never from the shape
	// of the text shown to the operator.
	ActionCopyFlag             = "copy_flag"
	ActionDownloadArtifact     = "download_artifact"
	ActionDownloadArtifactPath = "download_artifact_path"
)

type HistoryEntry struct {
	ID                                       int64
	StartedMS                                int64
	EndedMS                                  int64
	ActivityID                               int64
	ActivityVersion                          int64
	Position                                 int
	Label, Text, Detail, Instruction, Result string
	SessionID                                string `json:"session_id,omitempty"`
	EventKind                                string `json:"event_kind,omitempty"`
	ActionKind                               string `json:"action_kind,omitempty"`
	ActionTargetID                           string `json:"action_target_id,omitempty"`
	ActionCopy                               string `json:"action_copy,omitempty"`
	ActionFilename                           string `json:"action_filename,omitempty"`
}

func (p *Project) RecentHistory(id, role string, liveID int64) ([]HistoryEntry, error) {
	rows, err := p.DB.Query(historyQuery, id, liveID, id == p.Info.MainID, id == p.Info.MainID, role)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistoryEntry
	for rows.Next() {
		var x HistoryEntry
		var ts int64
		if err := rows.Scan(&ts, &x.ID, &x.Position, &x.Label, &x.Text, &x.Detail, &x.ActivityID, &x.EndedMS,
			&x.EventKind, &x.ActionKind, &x.ActionTargetID, &x.ActionCopy, &x.ActionFilename, &x.Instruction, &x.Result); err != nil {
			return nil, err
		}
		if x.Position >= 4 {
			x.StartedMS = ts
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Merge the latest turns and Main deliveries chronologically. Limit reads
// at the database so long sessions don't reload their entire transcripts.
const historyQuery = `
WITH recent_ids AS (
 SELECT id FROM turns WHERE session_id=? ORDER BY id DESC LIMIT 30
), recent AS (
 SELECT * FROM turns WHERE id IN (SELECT id FROM recent_ids UNION ALL SELECT ?)
), inbox AS (
 SELECT e.id,e.created_ms,e.kind,e.detail,coalesce(c.name,'') AS name,
  coalesce(f.id,'') AS flag_id,
  CASE WHEN e.kind='flag_found' THEN coalesce(f.value,e.detail) ELSE coalesce(f.value,'') END AS flag_value
 FROM events e
 LEFT JOIN challenges c ON c.id=e.challenge_id
 LEFT JOIN flags f ON e.kind GLOB 'flag_*' AND f.challenge_id=e.challenge_id AND (
   (e.kind='flag_found' AND f.value=e.detail)
   OR (e.kind<>'flag_found' AND f.id=e.detail)
 )
 WHERE ? AND ((e.kind GLOB 'flag_*' AND e.kind<>'flag_progress') OR e.kind IN ('writeup_ready','mcp_error','delivery_error'))
 ORDER BY e.id DESC LIMIT 20
), receipts AS (
 SELECT id,created_ms,detail,challenge_id FROM events
 WHERE ? AND kind='progress' ORDER BY id DESC LIMIT 100
), actions AS (
 SELECT * FROM tool_activity WHERE turn_id IN (SELECT id FROM recent)
 ORDER BY id DESC LIMIT 100
), retries AS (
 SELECT id,created_ms,detail,json_extract(detail,'$.turn_id') AS turn_id FROM events
 WHERE session_id=?1 AND kind='turn_retry' AND turn_id IN (SELECT id FROM recent)
 ORDER BY id DESC LIMIT 100
)
SELECT h.*,coalesce(io.instruction,''),coalesce(io.result,'') FROM (
SELECT queued_ms AS ts, id, 0 AS pos,
 CASE WHEN request_key LIKE 'upload:%' OR request_key LIKE 'user:%' THEN '你'
      WHEN request_key LIKE 'report:%' THEN '会话回报'
      WHEN request_key LIKE 'peer:%' THEN '会话消息'
      WHEN request_key LIKE 'assignment:%' OR request_key LIKE 'command:%' THEN '会话委派'
      WHEN request_key LIKE 'review:%' OR request_key LIKE 'verdict:%' OR request_key LIKE 'return:%' THEN '项目回执'
      WHEN request_key IS NOT NULL THEN '系统'
      WHEN session_id GLOB 'solver-*' OR session_id GLOB 'command-*' THEN '系统'
      ELSE '你' END AS label, message AS body, status AS detail, 0 AS activity_id, 0 AS ended,
 '' AS event_kind,'' AS action_kind,'' AS action_target_id,'' AS action_copy,'' AS action_filename FROM recent
UNION ALL SELECT finished_ms,id,1,CASE WHEN status='completed' THEN ? ELSE '系统' END,
 CASE WHEN status='interrupted' AND result='' THEN '上次运行中断，未重放原请求。'
      WHEN status='cancelled' AND result='' THEN '本轮已取消，详情见题目状态。'
      WHEN result='' THEN status ELSE result END, '', 0, 0,
 '','','','','' FROM recent WHERE finished_ms IS NOT NULL
UNION ALL SELECT created_ms,id,2,kind,name,detail,0,0,
 kind,CASE WHEN flag_id<>'' THEN 'copy_flag' ELSE '' END,flag_id,flag_value,'' FROM inbox
UNION ALL SELECT created_ms,id,5,'项目回执',detail,challenge_id,id,0,'','','','','' FROM receipts
UNION ALL SELECT created_ms,turn_id,7,'重试',json_extract(detail,'$.reason'),
 printf('%d/%d',json_extract(detail,'$.attempt'),json_extract(detail,'$.max_retries')),id,0,'','','','','' FROM retries
UNION ALL SELECT started_ms,turn_id,4,name,'',status,id,ended_ms,'','','','','' FROM actions
) h LEFT JOIN tool_io io ON h.pos=4 AND io.activity_id=h.activity_id ORDER BY ts,id,pos=1,pos,h.activity_id`

func (p *Project) TurnHistory(ctx context.Context, id string, after int64) ([]map[string]any, error) {
	rows, err := p.DB.QueryContext(ctx, "SELECT id,message,status,result FROM turns WHERE session_id=? AND id>? ORDER BY id LIMIT 100", id, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	history := []map[string]any{}
	for rows.Next() {
		var turn int64
		var msg, result, state string
		if err = rows.Scan(&turn, &msg, &state, &result); err != nil {
			return nil, err
		}
		history = append(history, map[string]any{"turn": turn, "message": msg, "result": result, "status": state})
	}
	return history, rows.Err()
}
