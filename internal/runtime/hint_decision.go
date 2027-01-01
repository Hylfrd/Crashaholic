package runtime

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// HintBoard exposes the facts Main needs to compare buying a Hint with the
// time, score, and environment opportunity foregone elsewhere. It never
// recommends a choice and never estimates solve duration.
func (r *Engine) HintBoard(challengeID string) (map[string]any, error) {
	c, err := r.resolveChallenge(challengeID)
	if err != nil {
		return nil, err
	}
	o, err := r.Options()
	if err != nil {
		return nil, err
	}
	limit, used, err := r.P.HintStatus(c.ID, c.Version)
	if err != nil {
		return nil, err
	}
	binding, bound, err := r.hintBinding(o.Server)
	if err != nil {
		return nil, err
	}
	costKnown := bound && binding.CostType != "unknown"

	progress, progressErr := r.P.FlagProgress(c.ID, c.Version)
	progressAvailable := progressErr == nil
	if progressErr != nil && !errors.Is(progressErr, sql.ErrNoRows) {
		return nil, progressErr
	}
	accepted, err := r.P.AcceptedFlagCount(c.ID, c.Version)
	if err != nil {
		return nil, err
	}
	env := map[string]any{"state": "none", "health": "unverified"}
	if slot, slotErr := r.P.EnvironmentSlot(c.ID, "primary"); slotErr == nil {
		env["state"] = slot.State
		env["slot"] = slot.Slot
		env["revision"] = slot.Revision
		env["updated_by"] = slot.UpdatedBy
		env["updated_ms"] = slot.UpdatedMS
	} else if !errors.Is(slotErr, sql.ErrNoRows) {
		return nil, slotErr
	}
	if value, envErr := r.readEnvironment(c.ID, c.Version); envErr == nil {
		env["request_state"] = value.State
		env["ready"] = value.Ready
		env["environment_known"] = value.Expected
	} else if !errors.Is(envErr, sql.ErrNoRows) {
		return nil, envErr
	}

	now := time.Now().UnixMilli()
	var remaining any
	deadlineKnown := o.End > 0
	if deadlineKnown {
		left := o.End - now
		if left < 0 {
			left = 0
		}
		remaining = left
	}
	cost := map[string]any{"known": costKnown, "type": "unknown", "value": 0, "scope": ""}
	if bound {
		cost = map[string]any{
			"known": costKnown, "type": binding.CostType, "value": binding.CostValue,
			"scope": binding.CostScope, "note": binding.CostNote,
			"binding_method": binding.Method,
		}
	}

	alternatives, err := r.hintAlternatives(c.ID)
	if err != nil {
		return nil, err
	}
	recent, err := r.recentHintDecisions(c.ID, c.Version, 3)
	if err != nil {
		return nil, err
	}
	projectSummary := r.hintProjectScoreSummary()
	container := map[string]any{"available": 0, "occupied": 0, "waiting": 0}
	if strings.TrimSpace(o.Server) != "" {
		if board, boardErr := r.EnvironmentBoard(o.Server); boardErr == nil {
			if value, ok := board["available"].(int); ok {
				container["available"] = value
			}
			if value, ok := board["occupied"].(int); ok {
				container["occupied"] = value
			}
			if values, ok := board["waiting"].([]map[string]any); ok {
				container["waiting"] = len(values)
			}
		}
	}

	score := map[string]any{
		"progress_available": progressAvailable, "accepted_flags": accepted,
		"hint_limit": limit, "hints_used": used,
	}
	if progressAvailable {
		score["flag_count"] = progress.FlagCount
		score["correct_flag_count"] = progress.CorrectFlagCount
		score["cumulative_score"] = progress.CumulativeScore
		score["total_score"] = progress.TotalScore
		score["is_completed"] = progress.IsCompleted
		score["evidence"] = progress.Evidence
		score["updated_ms"] = progress.UpdatedMS
	}
	return map[string]any{
		"challenge":             map[string]any{"id": c.ID, "name": c.Name, "external_id": c.ExternalID, "version": c.Version},
		"server":                o.Server,
		"binding":               map[string]any{"bound": bound, "method": binding.Method},
		"hint_cost":             cost,
		"score":                 score,
		"environment":           env,
		"time":                  map[string]any{"remaining_ms": remaining, "deadline_known": deadlineKnown, "in_run_window": r.runOpen(o)},
		"container_capacity":    container,
		"project_score":         projectSummary,
		"alternatives":          alternatives,
		"recent_hint_decisions": recent,
		"external_context":      "本地资源板不能证明总排名或与目标线的差距；需要时先调用平台只读记分板/排行榜工具，再把真实差距纳入机会成本。",
		"decision_frame": map[string]any{
			"buy_now":      "必须同时满足：确认真正卡住、当前所需环境合适、剩余时间足够行动、Hint 成本已知、收益值得扣分。",
			"continue":     "继续当前方向会占用时间，也可能继续占用容器名额；不要把预计解题时长当作事实。",
			"alternatives": "比较可转去处理的题目、容器等待队列和其他已明确的得分机会。",
		},
	}, nil
}

func (r *Engine) hintProjectScoreSummary() map[string]any {
	var count, completed, cumulative, total int64
	_ = r.P.DB.QueryRow(`SELECT count(*),
 coalesce(sum(CASE WHEN p.is_completed=1 THEN 1 ELSE 0 END),0),
 coalesce(sum(p.cumulative_score),0),coalesce(sum(p.total_score),0)
 FROM challenges c JOIN flag_progress p ON p.challenge_id=c.id AND p.version=c.version`).
		Scan(&count, &completed, &cumulative, &total)
	return map[string]any{
		"challenges_with_progress": count, "completed_challenges": completed,
		"reported_cumulative_score_sum": cumulative, "reported_total_score_sum": total,
		"note": "分数为各题平台回执累计的本地汇总；权威项目总分和排名以平台记分板为准。",
	}
}

func (r *Engine) hintAlternatives(excludeChallenge string) ([]map[string]any, error) {
	rows, err := r.P.DB.Query(`SELECT c.id,c.name,c.version,
 coalesce(p.flag_count,0),coalesce(p.correct_flag_count,0),
 coalesce(p.cumulative_score,0),coalesce(p.total_score,0),coalesce(p.is_completed,0),
 coalesce((SELECT e.state FROM challenge_environment e WHERE e.challenge_id=c.id AND e.version=c.version),'none')
 FROM challenges c LEFT JOIN flag_progress p ON p.challenge_id=c.id AND p.version=c.version
 WHERE c.id<>? AND coalesce(p.is_completed,0)=0
 ORDER BY coalesce(p.cumulative_score,0) DESC,c.rowid DESC,c.id LIMIT 20`, excludeChallenge)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, envState string
		var version, flags, correct, isCompleted int
		var cumulative, total int64
		if err := rows.Scan(&id, &name, &version, &flags, &correct, &cumulative, &total, &isCompleted, &envState); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"challenge_id": id, "name": name, "version": version,
			"flag_count": flags, "correct_flag_count": correct,
			"cumulative_score": cumulative, "total_score": total,
			"completed": isCompleted != 0, "environment_request_state": envState,
		})
	}
	return out, rows.Err()
}

func (r *Engine) recentHintDecisions(challengeID string, version, limit int) ([]map[string]any, error) {
	records, err := r.P.HintRecords(challengeID, version)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 20 {
		limit = 3
	}
	start := len(records) - limit
	if start < 0 {
		start = 0
	}
	out := make([]map[string]any, 0, len(records)-start)
	for _, record := range records[start:] {
		out = append(out, map[string]any{
			"hint_id": record.ID, "reason": record.Reason, "created_ms": record.CreatedMS,
			"decision_recorded": strings.TrimSpace(record.Decision) != "",
		})
	}
	return out, nil
}

func hintDecisionSnapshot(board map[string]any, reason string) string {
	return marshal(map[string]any{"reason": reason, "facts": board, "recorded_ms": time.Now().UnixMilli()})
}
