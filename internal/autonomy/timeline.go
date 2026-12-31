package autonomy

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Hylfrd/Crashaholic/agent"
)

const (
	maxTimelineText = 64 << 10
	maxToolDetail   = 64 << 10
)

func boundedTimelineText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	text = strings.ToValidUTF8(text, "�")
	for len(text) > limit {
		_, size := utf8.DecodeLastRuneInString(text)
		if size <= 0 {
			break
		}
		text = text[:len(text)-size]
	}
	return text + "\n…[truncated]"
}

func (s *store) queueTurn(sessionID, role, challengeID, source, message string) (TurnView, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		return TurnView{}, errors.New("turn message is empty")
	}
	if source == "" {
		source = "system"
	}
	now := nowMS()
	res, err := s.db.Exec(`INSERT INTO auto_turns
 (session_id,role,challenge_id,source,message,status,created_ms)
 VALUES(?,?,?,?,?,?,?)`, sessionID, role, challengeID, source,
		boundedTimelineText(message, maxTimelineText), "queued", now)
	if err != nil {
		return TurnView{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return TurnView{}, err
	}
	return s.turn(id)
}

func (s *store) turn(id int64) (TurnView, error) {
	var out TurnView
	err := s.db.QueryRow(`SELECT id,session_id,role,challenge_id,source,message,status,result,error,preview,
 tool_name,tool_detail,created_ms,started_ms,finished_ms FROM auto_turns WHERE id=?`, id).
		Scan(&out.ID, &out.SessionID, &out.Role, &out.ChallengeID, &out.Source, &out.Message,
			&out.Status, &out.Result, &out.Error, &out.Preview, &out.ToolName, &out.ToolDetail,
			&out.CreatedMS, &out.StartedMS, &out.FinishedMS)
	if err != nil {
		return TurnView{}, err
	}
	out.Activities, err = s.turnActivities(id)
	return out, err
}

func (s *store) startTurn(id int64) error {
	_, err := s.db.Exec(`UPDATE auto_turns SET status='running',started_ms=? WHERE id=? AND status='queued'`, nowMS(), id)
	return err
}

func (s *store) updateTurnPreview(id int64, text, tool, detail string) error {
	_, err := s.db.Exec(`UPDATE auto_turns SET preview=?,tool_name=?,tool_detail=? WHERE id=? AND status='running'`,
		boundedTimelineText(text, maxTimelineText), tool, boundedTimelineText(detail, maxToolDetail), id)
	return err
}

func (s *store) upsertTurnActivity(id int64, sessionID, callID, name, status, instruction, result string) error {
	now := nowMS()
	if callID == "" {
		callID = fmt.Sprintf("activity-%d", now)
	}
	name, status = strings.TrimSpace(name), strings.TrimSpace(status)
	_, err := s.db.Exec(`INSERT INTO auto_activities
 (turn_id,session_id,call_id,name,status,instruction,result,created_ms,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?)
 ON CONFLICT(turn_id,call_id) DO UPDATE SET name=excluded.name,status=excluded.status,
 instruction=CASE WHEN excluded.instruction<>'' THEN excluded.instruction ELSE auto_activities.instruction END,
 result=CASE WHEN excluded.result<>'' THEN excluded.result ELSE auto_activities.result END,
 updated_ms=excluded.updated_ms`,
		id, sessionID, callID, name, status,
		boundedTimelineText(instruction, maxToolDetail), boundedTimelineText(result, maxToolDetail), now, now)
	return err
}

func (s *store) finishTurn(id int64, result string, runErr error) error {
	status, detail := "completed", ""
	if runErr != nil {
		status, detail = "failed", runErr.Error()
	}
	_, err := s.db.Exec(`UPDATE auto_turns SET status=?,result=?,error=?,preview='',
 tool_name='',tool_detail='',finished_ms=? WHERE id=?`,
		status, boundedTimelineText(result, maxTimelineText), boundedTimelineText(detail, maxTimelineText), nowMS(), id)
	return err
}

func (s *store) turnActivities(turnID int64) ([]ToolActivity, error) {
	rows, err := s.db.Query(`SELECT id,turn_id,session_id,call_id,name,status,instruction,result,created_ms,updated_ms
 FROM auto_activities WHERE turn_id=? ORDER BY id`, turnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ToolActivity{}
	for rows.Next() {
		var a ToolActivity
		if err = rows.Scan(&a.ID, &a.TurnID, &a.SessionID, &a.CallID, &a.Name, &a.Status,
			&a.Instruction, &a.Result, &a.CreatedMS, &a.UpdatedMS); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *store) history(sessionID string, limit int) ([]TurnView, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT id FROM auto_turns WHERE session_id=? ORDER BY id LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	out := make([]TurnView, 0, len(ids))
	for _, id := range ids {
		turn, err := s.turn(id)
		if err != nil {
			return nil, err
		}
		out = append(out, turn)
	}
	return out, nil
}

func (s *store) preview(sessionID string) (TurnPreview, error) {
	var out TurnPreview
	var turnID int64
	rows, err := s.db.Query(`SELECT id FROM auto_turns WHERE session_id=? AND status='running' ORDER BY id DESC LIMIT 1`, sessionID)
	if err != nil {
		return out, err
	}
	if rows.Next() {
		if err = rows.Scan(&turnID); err != nil {
			rows.Close()
			return out, err
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return out, err
	}
	if turnID == 0 {
		return out, nil
	}
	err = s.db.QueryRow(`SELECT t.id,t.session_id,t.started_ms,t.preview,t.tool_name,t.tool_detail,
 (SELECT count(*) FROM auto_activities a WHERE a.turn_id=t.id)
 FROM auto_turns t WHERE t.id=?`, turnID).
		Scan(&out.ID, &out.SessionID, &out.StartedMS, &out.Text, &out.Tool, &out.Detail, &out.Activities)
	if errors.Is(err, sql.ErrNoRows) {
		return TurnPreview{}, nil
	}
	return out, err
}

func (s *store) queuedTurnIDs(role string) ([]int64, error) {
	rows, err := s.db.Query(`SELECT id FROM auto_turns WHERE role=? AND status='queued' ORDER BY id`, role)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *store) mainRecord(mainID string) (SessionRecord, error) {
	out := SessionRecord{ID: mainID, Role: "main", Status: "idle"}
	err := s.db.QueryRow(`SELECT id,role,challenge_id,message,status,result,error,created_ms,started_ms,finished_ms
 FROM auto_turns WHERE session_id=? ORDER BY id DESC LIMIT 1`, mainID).
		Scan(&out.TurnID, &out.Role, &out.ChallengeID, &out.Task, &out.Status, &out.Result,
			&out.Error, &out.CreatedMS, &out.StartedMS, &out.FinishedMS)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return SessionRecord{}, err
	}
	out.ID, out.Role = mainID, "main"
	var running, queued int
	if err = s.db.QueryRow(`SELECT
 coalesce(sum(status='running'),0),coalesce(sum(status='queued'),0)
 FROM auto_turns WHERE session_id=?`, mainID).Scan(&running, &queued); err != nil {
		return SessionRecord{}, err
	}
	out.Pending = queued
	switch {
	case running > 0:
		out.Status = "running"
	case queued > 0:
		out.Status = "queued"
	default:
		out.Status = "idle"
	}
	return out, nil
}

func (r *Runtime) turnCallbacks(turnID int64, sessionID string) (func(agent.ToolActivity), func(string, string)) {
	onTool := func(activity agent.ToolActivity) {
		name := strings.TrimSpace(activity.Name)
		status := strings.TrimSpace(activity.Status)
		if name == "" {
			name = "tool"
		}
		if status == "" {
			status = "running"
		}
		_ = r.store.upsertTurnActivity(turnID, sessionID, activity.CallID, name, status,
			activity.Instruction, activity.Result)
		turn, err := r.store.turn(turnID)
		if err != nil {
			return
		}
		detail := status
		if activity.Result != "" {
			detail = activity.Result
		} else if activity.Instruction != "" {
			detail = activity.Instruction
		}
		_ = r.store.updateTurnPreview(turnID, turn.Preview, name, detail)
	}
	emit := func(kind, detail string) {
		turn, err := r.store.turn(turnID)
		if err != nil {
			return
		}
		preview := turn.Preview
		switch kind {
		case "visible_delta":
			preview += detail
		case "text", "result":
			if preview == "" {
				preview = detail
			}
		default:
			return
		}
		_ = r.store.updateTurnPreview(turnID, preview, turn.ToolName, turn.ToolDetail)
	}
	return onTool, emit
}
