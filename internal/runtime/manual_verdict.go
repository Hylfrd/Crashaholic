package runtime

import (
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
		"仅在 Manual 项目中使用：用户在本轮直聊里明确告知某个候选 Flag 已通过或未通过时，按用户原意记录人工判定。先核对具体 flag_id；内部回报、平台事件或模型推测不能作为人工判定。",
		[]field{{name: "flag_id"}, choice("status", "accepted", "rejected")},
		func(a args) (any, error) {
			return r.recordFlagVerdict(a["flag_id"], a["status"], r.latestDirectUserText(userText))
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
	if r == nil || r.P == nil || r.P.Info.Mode != "manual" {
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
		pulse(r.network)
		return map[string]any{"flag_id": f.ID, "challenge_id": f.ChallengeID, "status": status, "updated": true}, nil
	}
	if !flagFound {
		return nil, errors.New("当前版本没有该候选 Flag")
	}
	return nil, errors.New("无法记录该候选判定")
}
