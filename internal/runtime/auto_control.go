package runtime

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

func (r *Runtime) autoComplete(challengeID string) (bool, error) {
	if r == nil || r.P == nil || r.P.Info.Mode != "auto" {
		return false, nil
	}
	c, err := r.P.Challenge(challengeID)
	if err != nil {
		return false, err
	}
	progress, err := r.P.AutoProgress(c.ID, c.Version)
	if err == nil {
		return progressComplete(progress), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	// Projects and simple MCP adapters that do not publish multi-flag progress
	// keep the previous single-accepted behavior.
	var accepted bool
	if err = r.P.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM flags f
 JOIN flag_sources s ON s.flag_id=f.id
 WHERE f.challenge_id=? AND s.version=? AND f.status='ACCEPTED')`, c.ID, c.Version).Scan(&accepted); err != nil {
		return false, err
	}
	return accepted, nil
}

func progressComplete(progress project.AutoProgress) bool {
	if progress.IsCompleted {
		return true
	}
	return progress.FlagCount > 0 && progress.CorrectFlagCount >= progress.FlagCount
}

func (r *Runtime) applyAutoSubmissionProgress(flag project.Flag, status string, data map[string]any) error {
	if r.P.Info.Mode != "auto" {
		return nil
	}
	c, err := r.P.Challenge(flag.ChallengeID)
	if err != nil {
		return err
	}
	progress, progressErr := r.P.AutoProgress(c.ID, c.Version)
	if progressErr != nil && !errors.Is(progressErr, sql.ErrNoRows) {
		return progressErr
	}
	hasProgress := progressErr == nil
	sawMulti := false
	if value, ok := autoInt(data, "flag_count", "total_flag_count", "totalFlagCount"); ok {
		progress.FlagCount, sawMulti = value, true
	}
	if value, ok := autoInt(data, "correct_flag_count", "correctFlagCount"); ok {
		progress.CorrectFlagCount, sawMulti = value, true
	}
	if value, ok := autoInt(data, "cumulative_score", "cumulativeScore"); ok {
		progress.CumulativeScore = value
	}
	if value, ok := autoInt(data, "total_score", "totalScore"); ok {
		progress.TotalScore = value
	}
	if value, ok := autoBool(data, "is_completed", "completed", "complete"); ok {
		progress.IsCompleted, sawMulti = value, true
	}
	if strings.EqualFold(status, "ACCEPTED") && !progress.IsCompleted {
		accepted, countErr := r.P.AutoAcceptedFlagCount(c.ID, c.Version)
		if countErr != nil {
			return countErr
		}
		if accepted > progress.CorrectFlagCount {
			progress.CorrectFlagCount = accepted
		}
		if !sawMulti && !hasProgress {
			// Backward compatibility for a platform that exposes only a single
			// accepted boolean and no flag count.
			progress.FlagCount, progress.CorrectFlagCount, progress.IsCompleted = 1, 1, true
		}
	}
	if !hasProgress && !sawMulti {
		return nil
	}
	progress.ChallengeID, progress.Version = c.ID, c.Version
	if progress.FlagCount > 0 && progress.CorrectFlagCount >= progress.FlagCount {
		if _, explicit := autoBool(data, "is_completed", "completed", "complete"); !explicit || progress.IsCompleted {
			progress.IsCompleted = true
		}
	}
	_, err = r.P.SetAutoProgress(progress)
	return err
}

func (r *Runtime) mainAutoTools() []tool.CoreTool {
	if r.P.Info.Mode != "auto" {
		return nil
	}
	return []tool.CoreTool{
		spec("record_auto_progress",
			"把平台实际返回答题进度登记为本题当前材料版本的权威多 Flag 状态。先按真实 schema 调用平台工具，再原样填写返回的 flag_count、correct_flag_count、is_completed 和分数，不要估算。",
			[]field{{name: "challenge_id"}, {name: "flag_count", min: 0, max: 1 << 20}, {name: "correct_flag_count", min: 0, max: 1 << 20},
				choice("is_completed", "true", "false"), {name: "cumulative_score", min: 0, max: 1 << 50, optional: true},
				{name: "total_score", min: 0, max: 1 << 50, optional: true}, {name: "evidence", optional: true, description: "平台返回中的完整相关字段或原文。"}},
			func(a args) (any, error) { return r.recordAutoProgress(a) }),
		spec("set_auto_hint_limit",
			"设置本题自动模式最多允许记录多少次已兑换 Hint；0 表示不设额外次数上限。Hint 是否兑换仍由 Main 根据剩余时间、分值、难度和证据自主决定。",
			[]field{{name: "challenge_id"}, {name: "limit", min: 0, max: 10000}},
			func(a args) (any, error) { return r.setAutoHintLimit(a) }),
		spec("auto_hint_status",
			"查看本题的 Hint 次数上限、已使用次数和最近记录，供 Main 决定是否值得兑换 Hint。",
			fields("challenge_id"), func(a args) (any, error) { return r.autoHintStatus(a) }),
		spec("record_auto_hint",
			"平台 Hint 调用已经成功后，登记兑换原因和实际提示。若已达上限会被拒绝；不要用本工具伪造已兑换。",
			fields("challenge_id", "reason", "result"),
			func(a args) (any, error) { return r.recordAutoHint(a) }),
	}
}

func (r *Runtime) autoChallenge(id string) (project.Challenge, error) {
	c, err := r.P.Challenge(strings.TrimSpace(id))
	if err == nil {
		return c, nil
	}
	all, listErr := r.P.Challenges()
	if listErr != nil {
		return project.Challenge{}, listErr
	}
	for _, candidate := range all {
		if candidate.ExternalID == strings.TrimSpace(id) {
			return candidate, nil
		}
	}
	return project.Challenge{}, err
}

func (r *Runtime) recordAutoProgress(a args) (any, error) {
	c, err := r.autoChallenge(a["challenge_id"])
	if err != nil {
		return nil, err
	}
	flagCount, err := strconv.Atoi(a["flag_count"])
	if err != nil {
		return nil, err
	}
	correct, err := strconv.Atoi(a["correct_flag_count"])
	if err != nil {
		return nil, err
	}
	completed := a["is_completed"] == "true"
	if flagCount > 0 && correct >= flagCount {
		completed = true
	}
	progress := project.AutoProgress{ChallengeID: c.ID, Version: c.Version,
		FlagCount: flagCount, CorrectFlagCount: correct, IsCompleted: completed, Evidence: a["evidence"]}
	if a["cumulative_score"] != "" {
		progress.CumulativeScore, _ = strconv.Atoi(a["cumulative_score"])
	}
	if a["total_score"] != "" {
		progress.TotalScore, _ = strconv.Atoi(a["total_score"])
	}
	return r.P.SetAutoProgress(progress)
}

func (r *Runtime) setAutoHintLimit(a args) (any, error) {
	c, err := r.autoChallenge(a["challenge_id"])
	if err != nil {
		return nil, err
	}
	limit, _ := strconv.Atoi(a["limit"])
	if err = r.P.SetAutoHintLimit(c.ID, c.Version, limit); err != nil {
		return nil, err
	}
	return map[string]any{"challenge_id": c.ID, "version": c.Version, "hint_limit": limit}, nil
}

func (r *Runtime) autoHintStatus(a args) (any, error) {
	c, err := r.autoChallenge(a["challenge_id"])
	if err != nil {
		return nil, err
	}
	limit, used, err := r.P.AutoHintStatus(c.ID, c.Version)
	if err != nil {
		return nil, err
	}
	records, err := r.P.AutoHintRecords(c.ID, c.Version)
	return map[string]any{"challenge_id": c.ID, "version": c.Version, "hint_limit": limit,
		"hints_used": used, "records": records}, err
}

func (r *Runtime) recordAutoHint(a args) (any, error) {
	c, err := r.autoChallenge(a["challenge_id"])
	if err != nil {
		return nil, err
	}
	return r.P.RecordAutoHint(c.ID, c.Version, a["reason"], a["result"])
}

func autoInt(data map[string]any, keys ...string) (int, bool) {
	for _, key := range keys {
		if value, ok := autoValue(data, key); ok {
			switch n := value.(type) {
			case float64:
				return int(n), true
			case int:
				return n, true
			case json.Number:
				v, err := strconv.Atoi(n.String())
				return v, err == nil
			}
		}
	}
	return 0, false
}

func autoBool(data map[string]any, keys ...string) (bool, bool) {
	for _, key := range keys {
		if value, ok := autoValue(data, key); ok {
			if b, ok := value.(bool); ok {
				return b, true
			}
		}
	}
	return false, false
}

func autoValue(data map[string]any, key string) (any, bool) {
	if data == nil {
		return nil, false
	}
	if value, ok := data[key]; ok {
		return value, true
	}
	for _, value := range data {
		switch nested := value.(type) {
		case map[string]any:
			if value, ok := autoValue(nested, key); ok {
				return value, true
			}
		case []any:
			for _, item := range nested {
				if object, ok := item.(map[string]any); ok {
					if value, ok := autoValue(object, key); ok {
						return value, true
					}
				}
			}
		}
	}
	return nil, false
}
