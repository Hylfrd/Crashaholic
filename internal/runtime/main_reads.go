package runtime

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/norma/tool"
)

func userTurn(key string) bool {
	return strings.HasPrefix(key, "user:") || strings.HasPrefix(key, "upload:")
}

func (r *Runtime) mainReads() []tool.CoreTool {
	optionalID := field{name: "challenge_id", optional: true}
	paging := func(base ...field) []field {
		return append(base, field{name: "before", min: 1, max: 1<<53 - 1, optional: true, description: "按最新在前翻页，传上页 next_before。"},
			field{name: "limit", min: 1, max: 50, optional: true})
	}
	files := []field{{name: "challenge_id"}, choice("area", "source", "shared"), {name: "path"}}
	return []tool.CoreTool{
		spec("material_drafts", "分页查看待补材料的平台题，按题号用 contest_import 复查。", paging(), r.draftList),
		spec("project_status", "项目开关、运行窗口、题目与队列计数。题目详情用 conversation_get。", nil, r.summary),
		spec("project_usage", "项目或单题累计 Token。", []field{optionalID}, r.usageSummary),
		spec("conversation_list", "分页列出本地题目、版本及判定，非远端目录。", paging(), r.listConversations),
		spec("conversation_get", "核对单题、开关、版本、平台关联和报告状态。", fields("challenge_id"), r.conversationGet),
		spec("session_list", "按题列出成员及运行状态。", paging(field{name: "challenge_id"}), r.sessionList),
		spec("session_status", "查看项目内指定成员最近结果、队列和 Token。", fields("session_id"), r.sessionStatus),
		spec("session_history", "分页读指定会话的消息和回复摘要；长文本传 turn_id、part 和 offset 续读。不包含内部推理。", paging(field{name: "session_id"}, field{name: "turn_id", min: 1, max: 1<<53 - 1, optional: true}, field{name: "part", choices: []string{"message", "result"}, optional: true}, field{name: "byte_offset", min: 0, max: 1<<53 - 1, optional: true}, field{name: "offset", min: 1, max: 1<<53 - 1, optional: true}), r.sessionHistory),
		spec("project_events", "分页查看项目或单题活动。", paging(optionalID), r.eventPage),
		spec("delivery_history", "按项目或题号查历次交付、判定和版本来源，current 表示本版当前记录。", paging(optionalID), r.deliveryPage),
		spec("list_files", "列出题目原件或已发布共享文件。根目录用 .。", pageFields(files, true), r.mainFile("list")),
		spec("read_file", "按页读题目原件或已发布共享文件。", pageFields(files, false), r.mainFile("read")),
	}
}

func (r *Runtime) summary(args) (any, error) {
	o, err := r.Options()
	if err != nil {
		return nil, err
	}
	unread, err := r.unreadCount()
	if err != nil {
		return nil, err
	}
	watch, err := r.watchStatus(o)
	if err != nil {
		return nil, err
	}
	var drafts int64
	if err = r.P.DB.QueryRow("SELECT count(*) FROM material_drafts WHERE server=?", o.Server).Scan(&drafts); err != nil {
		return nil, err
	}
	var total, running, queued, accepted, delivered, unknown, last int64
	err = r.P.DB.QueryRow(`SELECT (SELECT count(*) FROM challenges),
 (SELECT count(*) FROM turns WHERE status='running'),(SELECT count(*) FROM turns WHERE status='queued'),
 count(*) FILTER(WHERE status='ACCEPTED'),count(*) FILTER(WHERE status='DELIVERED'),count(*) FILTER(WHERE status='UNKNOWN'),
 (SELECT coalesce(max(id),0) FROM events) FROM current_flags`).Scan(&total, &running, &queued, &accepted, &delivered, &unknown, &last)
	return map[string]any{"pending_materials": drafts, "inbox_unread": unread, "platform_watch": watch, "name": r.P.Info.Name, "mode": r.P.Info.Mode, "options": o, "in_window": o.InWindow(r.P.Info.Mode), "conversations": total, "running_turns": running, "queued_turns": queued, "accepted": accepted, "delivered_local": delivered, "unknown": unknown, "latest_event": last}, err
}

func (r *Runtime) usageSummary(a args) (any, error) {
	var total, n int64
	id := a["challenge_id"]
	if id != "" {
		if _, e := r.P.Challenge(id); e != nil {
			return nil, e
		}
	}
	err := r.P.DB.QueryRow(`SELECT count(*),coalesce(sum(t.total),0) FROM sessions s LEFT JOIN session_tokens t ON s.id=t.session_id WHERE ?='' OR s.challenge_id=?`, id, id).Scan(&n, &total)
	return map[string]int64{"sessions": n, "tokens": total}, err
}

func (r *Runtime) conversationGet(a args) (any, error) {
	c, err := r.P.Challenge(a["challenge_id"])
	if err != nil {
		return nil, err
	}
	o, err := r.Options()
	if err != nil {
		return nil, err
	}
	item, err := r.conversationState(c, o)
	if err != nil {
		return nil, err
	}
	team, _ := item["sessions"].([]SessionState)
	item["session_count"] = len(team)
	var current string
	if err = r.P.DB.QueryRow("SELECT coalesce((SELECT id FROM current_flags WHERE challenge_id=?),'')", c.ID).Scan(&current); err != nil {
		return nil, err
	}
	item["flag_id"] = current
	delete(item, "sessions")
	item["in_window"] = o.InWindow(r.P.Info.Mode)
	return item, nil
}

func (r *Runtime) mainFile(op string) func(args) (any, error) {
	return func(a args) (any, error) {
		c, err := r.P.Challenge(a["challenge_id"])
		if err != nil {
			return nil, err
		}
		var shared string
		if a["area"] == "shared" {
			shared, err = r.P.SharedDir(c)
			if err != nil {
				return nil, err
			}
		}
		return r.file(project.Session{SourceDir: c.SourceDir, SharedDir: shared}, a, op)
	}
}

// The query selects a stable integer cursor and a bounded JSON row. Apply
// pagination after filtering, so noisy events cannot push reports out of view.
func (r *Runtime) feed(a args, query string, params ...any) (any, error) {
	before, err := pageNumber(a, "before", 1<<53-1, 1, 1<<53-1)
	if err != nil {
		return nil, err
	}
	limit, err := pageNumber(a, "limit", 15, 1, 50)
	if err != nil {
		return nil, err
	}
	rows, err := r.P.DB.Query(query+" ORDER BY 1 DESC LIMIT ?", append(params, before, limit+1)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []json.RawMessage{}
	out := map[string]any{}
	var last int64
	size := 0
	for rows.Next() {
		var key int64
		var v json.RawMessage
		var raw string
		if err = rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		var data map[string]any
		if err = json.Unmarshal([]byte(raw), &data); err != nil {
			return nil, err
		}
		for k, value := range data {
			if text, ok := value.(string); ok {
				data[k] = agent.RedactResearchText(text)
			}
		}
		v, err = json.Marshal(data)
		if err != nil {
			return nil, err
		}
		size += len(v) + 1
		if int64(len(items)) >= limit || size > pageContentBytes {
			if last == 0 {
				return nil, errors.New("记录过长，请改查单条详情")
			}
			out["next_before"] = last
			break
		}
		items = append(items, v)
		last = key
	}
	out["items"] = items
	return out, rows.Err()
}

func (r *Runtime) listConversations(a args) (any, error) {
	return r.feed(a, `WITH topics AS (
 SELECT rowid AS seq,*,coalesce(nullif(lower(trim(category)),''),'未分类') AS grp FROM challenges
), groups AS (
 SELECT *,min(seq) OVER (PARTITION BY grp) AS first_seq FROM topics
), numbered AS (
 SELECT *,row_number() OVER (ORDER BY first_seq,seq) AS display_number FROM groups
)
 SELECT c.seq,json_object('display_number',c.display_number,'challenge_id',c.id,'name',substr(c.name,1,240),'version',c.version,
 'category',substr(c.category,1,80),'source',c.source,'paused',k.paused,'reason',k.reason,'verdict',f.status)
 FROM numbered c LEFT JOIN challenge_control k ON k.challenge_id=c.id
 LEFT JOIN current_flags f ON f.challenge_id=c.id WHERE c.seq<?`)
}

func (r *Runtime) sessionList(a args) (any, error) {
	id := a["challenge_id"]
	if _, e := r.P.Challenge(id); e != nil {
		return nil, e
	}
	return r.feed(a, `SELECT s.rowid,json_object('session_id',s.id,'parent_id',s.parent_id,'role',s.role,
 'source_version',s.version,'turn_status',coalesce(t.status,'idle'),'pending',
 (SELECT count(*) FROM turns WHERE session_id=s.id AND status='queued'))
 FROM sessions s LEFT JOIN turns t ON t.id=(SELECT id FROM turns WHERE session_id=s.id AND status!='delivered'
 ORDER BY status='running' DESC,id DESC LIMIT 1)
 WHERE s.challenge_id=? AND s.rowid<?`, id)
}

func (r *Runtime) sessionStatus(a args) (any, error) {
	s, err := r.P.Session(a["session_id"])
	if err != nil {
		return nil, err
	}
	team, err := r.team(s.ChallengeID)
	if err != nil {
		return nil, err
	}
	for _, st := range team {
		if st.ID == s.ID {
			st.Result = agent.RedactResearchText(st.Result)
			var total int64
			err = r.P.DB.QueryRow("SELECT coalesce(sum(total),0) FROM session_tokens WHERE session_id=?", s.ID).Scan(&total)
			return map[string]any{"session": st, "challenge_id": s.ChallengeID, "tokens": total}, err
		}
	}
	return nil, errors.New("会话不存在")
}

func (r *Runtime) sessionHistory(a args) (any, error) {
	s, err := r.P.Session(a["session_id"])
	if err != nil {
		return nil, err
	}
	if a["turn_id"] != "" {
		if a["before"] != "" || a["part"] == "" {
			return nil, errors.New("单条续读需要 part，不使用 before")
		}
		var body string
		err = r.P.DB.QueryRow("SELECT CASE WHEN ?='message' THEN message ELSE result END FROM turns WHERE session_id=? AND id=?", a["part"], s.ID, a["turn_id"]).Scan(&body)
		if err != nil {
			return nil, err
		}
		body = agent.RedactResearchText(body)
		return readContent(strings.NewReader(body), int64(len(body)), a, r.Config.Tools.ReadMax)
	}
	if a["part"] != "" || a["offset"] != "" || a["byte_offset"] != "" {
		return nil, errors.New("续读需要 turn_id 和 part")
	}
	return r.feed(a, `SELECT t.id,json_object('turn_id',t.id,'status',t.status,'time_ms',t.queued_ms,'version',v.version,
 'message',substr(t.message,1,600),'result',substr(t.result,1,600),'truncated',length(t.message)>600 OR length(t.result)>600)
 FROM turns t LEFT JOIN turn_versions v ON v.turn_id=t.id WHERE t.session_id=? AND t.id<?`, s.ID)
}

func (r *Runtime) eventPage(a args) (any, error) {
	id := a["challenge_id"]
	query := `SELECT id,json_object('id',id,'time_ms',created_ms,'kind',kind,'challenge_id',challenge_id,'session_id',session_id,
 'detail',substr(detail,1,800)) FROM events WHERE (?='' OR challenge_id=?) AND id>?`
	return r.feed(a, query+" AND id<?", id, id, 0)
}

func (r *Runtime) deliveryPage(a args) (any, error) {
	id := a["challenge_id"]
	return r.feed(a, `SELECT f.rowid,json_object('flag_id',f.id,'challenge_id',f.challenge_id,'status',f.status,'session_id',f.session_id,
 'value',f.value,'receipt',substr(f.receipt,1,1200),'current',EXISTS(SELECT 1 FROM current_flags x WHERE x.id=f.id),
 'versions',(SELECT group_concat(DISTINCT version) FROM flag_sources WHERE flag_id=f.id))
 FROM flags f WHERE (?='' OR f.challenge_id=?) AND f.rowid<?`, id, id)
}
