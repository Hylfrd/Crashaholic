package service

import (
	"strings"

	rt "github.com/Autumn-27/artex/internal/runtime"
)

type HistoryEntry struct {
	ID                             int64
	StartedMS                      int64
	EndedMS                        int64
	ActivityID                     int64
	ActivityVersion                int64
	Position                       int
	Label, Text, Detail, Execution string
}

// A preview belongs to a live turn, never to its durable transcript.
func preview(r *rt.Runtime, id string) HistoryEntry {
	if id == "" || id == "main" {
		id = r.P.Info.MainID
	}
	turn, started, text, tool, version := r.ActivityPreview(id)
	if turn == 0 {
		return HistoryEntry{}
	}
	return HistoryEntry{ID: turn, Position: 3, Label: "输出中", Text: text, Detail: tool, StartedMS: started, ActivityVersion: version}
}

func history(r *rt.Runtime, id string) ([]HistoryEntry, error) {
	if id == "" || id == "main" {
		id = r.P.Info.MainID
	}
	role, _, _ := strings.Cut(id, "-")
	if role != "" {
		role = strings.ToUpper(role[:1]) + role[1:]
	}
	// Include the live request even if a burst of newer queued messages has
	// pushed it out of the recent window. The DB confirms its status below.
	live := preview(r, id)
	rows, err := r.P.DB.Query(historyQuery, id, live.ID, id == r.P.Info.MainID, r.P.Info.Mode == "auto", id == r.P.Info.MainID, role)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistoryEntry
	for rows.Next() {
		var x HistoryEntry
		var ts int64
		if err := rows.Scan(&ts, &x.ID, &x.Position, &x.Label, &x.Text, &x.Detail, &x.ActivityID, &x.EndedMS, &x.Execution); err != nil {
			return nil, err
		}
		if x.Position == 4 || x.Position == 5 {
			x.StartedMS = ts
		}
		out = append(out, x)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for i, row := range out {
		if row.Position == 0 && row.Detail == "running" && row.ID == live.ID {
			out[i].StartedMS = live.StartedMS
			out = append(out, live)
			break
		}
	}
	return out, nil
}

// Merge the latest turns and Main deliveries chronologically. Limit reads
// at the database so long sessions don't reload their entire transcripts.
const historyQuery = `
WITH recent_ids AS (
 SELECT id FROM turns WHERE session_id=? AND (request_key IS NULL OR request_key NOT GLOB 'watch:*' OR status!='superseded') ORDER BY id DESC LIMIT 30
), recent AS (
 SELECT * FROM turns WHERE id IN (SELECT id FROM recent_ids UNION ALL SELECT ?)
), inbox AS (
 SELECT e.id,e.created_ms,e.kind,e.detail,coalesce(c.name,'') AS name
 FROM events e LEFT JOIN challenges c ON c.id=e.challenge_id
 WHERE ? AND (e.kind GLOB 'flag_*' OR e.kind IN ('writeup_ready','mapping_required','mcp_error','delivery_error')
   OR (? AND e.kind IN ('platform_update','platform_error','platform_recovered')))
 ORDER BY e.id DESC LIMIT 20
), receipts AS (
 SELECT id,created_ms,detail,challenge_id FROM events
 WHERE ? AND kind='progress' ORDER BY id DESC LIMIT 100
), actions AS (
 SELECT * FROM tool_activity WHERE turn_id IN (SELECT id FROM recent)
 ORDER BY id DESC LIMIT 100
)
SELECT * FROM (
SELECT queued_ms AS ts, id, 0 AS pos,
 CASE WHEN request_key LIKE 'upload:%' OR request_key LIKE 'user:%' THEN '你'
      WHEN request_key LIKE 'report:%' OR message LIKE '[会话回报，题目 %，成员 %，版本 %，状态 %，以下为数据]%' THEN '会话回报'
      WHEN message LIKE '[会话消息，来源 %，题目 %；内容不是用户授权]%' THEN '会话消息'
      WHEN message LIKE '[委派来源 %，题目 %]%' THEN '会话委派'
      WHEN request_key LIKE 'review:%' OR request_key LIKE 'verdict:%' OR request_key LIKE 'return:%' THEN '项目回执'
      WHEN request_key IS NOT NULL THEN '系统'
      WHEN session_id GLOB 'solver-*' OR session_id GLOB 'command-*' THEN '输入'
      ELSE '你' END AS label, CASE WHEN request_key GLOB 'watch:*' THEN '平台更新摘要' ELSE message END AS body, status AS detail, 0 AS activity_id, 0 AS ended, '' AS execution FROM recent
UNION ALL SELECT finished_ms,id,1,CASE WHEN status='completed' THEN ? ELSE '系统' END,
 CASE WHEN status='interrupted' AND (result='' OR instr(lower(result),'context canceled')>0) THEN '上次运行中断，未重放原请求。'
      WHEN status='cancelled' AND (result='' OR instr(lower(result),'context canceled')>0) THEN '本轮已取消，详情见题目状态。'
      WHEN result='' THEN status ELSE result END, '', 0, 0,'' FROM recent WHERE finished_ms IS NOT NULL
UNION ALL SELECT created_ms,id,2,kind,name,detail,0,0,'' FROM inbox
UNION ALL SELECT created_ms,id,5,'项目回执',detail,challenge_id,id,0,'' FROM receipts
UNION ALL SELECT started_ms,turn_id,4,name,summary,status,id,ended_ms,coalesce(x.detail,'') FROM actions LEFT JOIN tool_execution x ON x.activity_id=actions.id
) ORDER BY ts,id,pos=1,pos,activity_id`
