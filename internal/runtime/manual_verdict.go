package runtime

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
)

// Manual projects have no platform receipt. A direct user statement is the
// authoritative verdict source, so Main receives this tool only on direct user
// turns in manual mode.
func (r *Runtime) recordFlagVerdictTool(userText string) tool.CoreTool {
	return spec("record_flag_verdict",
		"仅在 Manual 项目中使用：用户在本轮直聊里明确告知某个候选 Flag 已通过或未通过时，按用户原意记录人工判定。先核对具体 flag_id；内部回报、平台事件或模型推测不能作为人工判定。只有用户明确表示整题已经全部完成时，才把 is_completed 设为 true。",
		[]field{{name: "flag_id"}, choice("status", "accepted", "rejected"),
			func() field {
				f := choice("is_completed", "true", "false")
				f.optional = true
				f.description = "仅 accepted 时有效；用户明确确认整题全部完成才填 true。"
				return f
			}()},
		func(a args) (any, error) {
			return r.recordFlagVerdictState(a["flag_id"], a["status"], r.latestDirectUserText(userText), a["is_completed"] == "true")
		})
}

// A user message that arrives while Main is running may be injected into the
// same model turn and marked delivered instead of being scheduled separately.
// The authority check must see that newer message, not only the message that
// originally started the turn.
func (r *Runtime) latestDirectUserText(fallback string) string {
	if r == nil || r.P == nil || r.P.Info.MainID == "" {
		return fallback
	}
	var text string
	err := r.P.DB.QueryRow(`SELECT message FROM turns
 WHERE session_id=? AND
  (status='running' OR
   status='delivered' AND id>coalesce((SELECT max(id) FROM turns WHERE session_id=? AND status='running'),0))
  AND (request_key GLOB 'user:*' OR request_key GLOB 'upload:*')
 ORDER BY id DESC LIMIT 1`, r.P.Info.MainID, r.P.Info.MainID).Scan(&text)
	if err != nil || strings.TrimSpace(text) == "" {
		return fallback
	}
	return text
}

func explicitUserFlagVerdict(text, status string) bool {
	lower := normalizeConfirmationText(text)
	if lower == "" || strings.ContainsAny(lower, "?？") ||
		strings.Contains(lower, "是否") || strings.Contains(lower, "是不是") ||
		strings.Contains(lower, "哪些") || strings.Contains(lower, "哪个") ||
		strings.HasSuffix(lower, "吗") || strings.HasSuffix(lower, "么") {
		return false
	}
	rejected := []string{"未通过", "没通过", "不通过", "不正确", "不对", "错误", "失败了", "无效", "rejected", "wrong", "failed", "incorrect"}
	accepted := []string{"已通过", "通过了", "确认通过", "正确", "成功", "有效", "accepted", "passed", "pass", "valid"}
	contains := func(words []string) bool {
		for _, word := range words {
			if hasConfirmationWord(lower, word) {
				return true
			}
		}
		return false
	}
	switch status {
	case "ACCEPTED":
		return !contains(rejected) && contains(accepted)
	case "REJECTED":
		return contains(rejected)
	default:
		return false
	}
}

func (r *Runtime) recordFlagVerdict(flagID, status, userText string) (map[string]any, error) {
	return r.recordFlagVerdictState(flagID, status, userText, false)
}

func explicitUserChallengeCompletion(text string) bool {
	lower := normalizeConfirmationText(text)
	if lower == "" || strings.ContainsAny(lower, "?？") || strings.HasSuffix(lower, "吗") || strings.HasSuffix(lower, "么") {
		return false
	}
	for _, word := range []string{"完成", "做完", "全部通过", "都通过", "所有 flag", "所有flag", "最后一枚", "全对", "all flags", "complete", "finished"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

func (r *Runtime) recordFlagVerdictState(flagID, status, userText string, completed bool) (map[string]any, error) {
	if r == nil || r.P == nil || r.modePolicy().Name() != "manual" {
		return nil, errors.New("只有手动项目可以记录用户人工判定")
	}
	flagID = strings.TrimSpace(flagID)
	status = strings.ToUpper(strings.TrimSpace(status))
	if status != "ACCEPTED" && status != "REJECTED" {
		return nil, errors.New("status 只能是 accepted 或 rejected")
	}
	if !explicitUserFlagVerdict(userText, status) {
		return nil, errors.New("当前用户消息没有明确确认该候选是通过还是未通过")
	}
	if completed && status != "ACCEPTED" {
		return nil, errors.New("只有 accepted 判定可以标记整题完成")
	}
	if completed && !explicitUserChallengeCompletion(userText) {
		return nil, errors.New("当前用户消息没有明确确认整题已经全部完成")
	}
	flags, err := r.P.CurrentFlags()
	if err != nil {
		return nil, err
	}
	var flagFound bool
	for _, f := range flags {
		if f.ID != flagID {
			continue
		}
		flagFound = true
		if f.Status == status {
			return map[string]any{"flag_id": f.ID, "challenge_id": f.ChallengeID, "status": f.Status, "updated": false}, nil
		}
		if f.Status != "DELIVERED" && f.Status != "FOUND" && f.Status != "UNKNOWN" {
			return nil, errors.New("当前候选已进入提交或终态，请先核对；不能覆盖已有正式状态")
		}
		receipt := marshal(map[string]any{
			"status": strings.ToLower(status), "source": "user", "recorded_ms": time.Now().UnixMilli(),
		})
		if err := r.P.SetFlagStatus(f.ID, status, receipt); err != nil {
			return nil, err
		}
		if status == "ACCEPTED" {
			c, err := r.P.Challenge(f.ChallengeID)
			if err != nil {
				return nil, err
			}
			progress, progressErr := r.P.FlagProgress(c.ID, c.Version)
			if progressErr != nil && !errors.Is(progressErr, sql.ErrNoRows) {
				return nil, progressErr
			}
			accepted, err := r.P.AcceptedFlagCount(c.ID, c.Version)
			if err != nil {
				return nil, err
			}
			progress.ChallengeID, progress.Version = c.ID, c.Version
			if accepted > progress.CorrectFlagCount {
				progress.CorrectFlagCount = accepted
			}
			if completed {
				progress.IsCompleted = true
			}
			progress.Evidence = "用户人工判定"
			if _, err = r.P.SetFlagProgress(progress); err != nil {
				return nil, err
			}
		}
		pulse(r.network)
		complete, _ := r.challengeComplete(f.ChallengeID)
		return map[string]any{"flag_id": f.ID, "challenge_id": f.ChallengeID, "status": status,
			"updated": true, "is_completed": complete}, nil
	}
	if !flagFound {
		return nil, errors.New("当前版本没有该候选 Flag")
	}
	return nil, errors.New("无法记录该候选判定")
}
