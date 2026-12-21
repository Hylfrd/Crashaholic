package service

import (
	rt "github.com/Autumn-27/artex/internal/runtime"
	"strings"
)

type HistoryEntry struct {
	ID                  int64
	Position            int
	Label, Text, Detail string
}

func history(r *rt.Runtime, id string) ([]HistoryEntry, error) {
	if id == "" || id == "main" {
		id = r.P.Info.MainID
	}
	role, _, _ := strings.Cut(id, "-")
	if role != "" {
		role = strings.ToUpper(role[:1]) + role[1:]
	}
	rows, err := r.P.DB.Query(historyQuery, id, id == r.P.Info.MainID, role)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistoryEntry
	for rows.Next() {
		var x HistoryEntry
		var ts int64
		if err := rows.Scan(&ts, &x.ID, &x.Position, &x.Label, &x.Text, &x.Detail); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Merge the latest turns and Main deliveries chronologically. Limit reads
// at the database so long sessions don't reload their entire transcripts.
const historyQuery = `
WITH recent AS (
 SELECT * FROM turns WHERE session_id=? ORDER BY id DESC LIMIT 30
), inbox AS (
 SELECT e.id,e.created_ms,e.kind,e.detail,coalesce(c.name,'') AS name
 FROM events e LEFT JOIN challenges c ON c.id=e.challenge_id
 WHERE ? AND (e.kind GLOB 'flag_*' OR e.kind IN ('writeup_ready','mapping_required','mcp_error','delivery_error'))
 ORDER BY e.id DESC LIMIT 20
)
SELECT queued_ms AS ts, id, 0 AS pos,
 CASE WHEN request_key LIKE 'upload:%' OR request_key LIKE 'user:%' THEN '你'
      WHEN request_key LIKE 'report:%' OR message LIKE '[会话回报，题目 %，成员 %，版本 %，状态 %，以下为数据]%' THEN '会话回报'
      WHEN message LIKE '[会话消息，来源 %，题目 %；内容不是用户授权]%' THEN '会话消息'
      WHEN message LIKE '[委派来源 %，题目 %]%' THEN '会话委派'
      WHEN request_key LIKE 'review:%' OR request_key LIKE 'verdict:%' OR request_key LIKE 'return:%' THEN '项目回执'
      WHEN request_key IS NOT NULL THEN '系统'
      WHEN session_id GLOB 'solver-*' OR session_id GLOB 'command-*' THEN '输入'
      ELSE '你' END AS label, message AS body, status AS detail FROM recent
UNION ALL SELECT finished_ms,id,1,CASE WHEN status='completed' THEN ? ELSE '系统' END,
 CASE WHEN status='interrupted' AND (result='' OR instr(lower(result),'context canceled')>0) THEN '上次运行中断，未重放原请求。'
      WHEN status='cancelled' AND (result='' OR instr(lower(result),'context canceled')>0) THEN '本轮已取消，详情见题目状态。'
      WHEN result='' THEN status ELSE result END, '' FROM recent WHERE finished_ms IS NOT NULL
UNION ALL SELECT created_ms,id,2,kind,name,detail FROM inbox
ORDER BY ts,id,pos`
