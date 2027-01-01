package manual

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
)

type humanRequest struct {
	ID          string `json:"request_id"`
	ChallengeID string `json:"challenge_id"`
	Challenge   string `json:"challenge_name,omitempty"`
	SessionID   string `json:"session_id"`
	Version     int    `json:"version"`
	Question    string `json:"question"`
	Evidence    string `json:"evidence,omitempty"`
	Status      string `json:"status"`
	Answer      string `json:"answer,omitempty"`
	CreatedMS   int64  `json:"created_ms"`
	ResolvedMS  int64  `json:"resolved_ms,omitempty"`
}

// MainTools adds only Manual-specific read capabilities to the shared Main
// tool set.
func (r *Runtime) MainTools(core *runtime.Engine, _ project.Session) []tool.CoreTool {
	return []tool.CoreTool{r.listHumanRequestsTool(core)}
}

// RoleTools adds the human-help capability to Manual solving sessions.
func (r *Runtime) RoleTools(core *runtime.Engine, s project.Session) []tool.CoreTool {
	if s.Role != "triage" && s.Role != "command" && s.Role != "solver" {
		return nil
	}
	return []tool.CoreTool{r.requestUserHelpTool(core, s)}
}

// MainEdits are exposed only on direct user turns by the shared engine.
func (r *Runtime) MainEdits(core *runtime.Engine, _ project.Session, _ string, userText, _ string) []tool.CoreTool {
	return []tool.CoreTool{
		r.recordFlagVerdictTool(core, userText),
		r.answerUserHelpTool(core),
		r.dismissUserHelpTool(core),
		r.provideEnvironmentTool(core),
	}
}

// MainTurnTools has no additional Manual-only turn injection. Helper grants
// and common edits are supplied by the shared engine.
func (r *Runtime) MainTurnTools(*runtime.Engine, project.Session, runtime.Options, bool, string, string) []tool.CoreTool {
	return nil
}

func (r *Runtime) requestUserHelpTool(core *runtime.Engine, s project.Session) tool.CoreTool {
	return runtime.NewTool(
		"request_user_help",
		"手动项目专属：遇到 OCR/图片识别不清、题面信息缺失等必须由用户确认的问题时调用。先用 publish_file 发布证据，再填 evidence 为逗号分隔的 artifact_id。调用后本会话进入等待用户状态，不会继续运行；不要猜测、不要用本工具问自己能从材料验证的问题。自动项目拒绝使用。",
		[]runtime.ToolField{
			runtime.TextField("question", "要问用户的具体问题，说明已核对的事实、候选范围和为什么无法自行确认。", false),
			runtime.TextField("evidence", "可选，逗号或换行分隔的已发布 artifact_id（publish_file 返回），用于让 Main 把证据发给用户。", true),
		},
		func(a runtime.ToolArgs) (any, error) {
			return core.RequestUserHelp(s.ID, a["question"], a["evidence"])
		},
	)
}

func (r *Runtime) listHumanRequestsTool(core *runtime.Engine) tool.CoreTool {
	return runtime.NewTool(
		"list_human_requests",
		"查看等待用户回答的求助请求（request_id、题目、提问会话、问题、证据 artifact_id）。自动项目不提供。",
		nil,
		func(runtime.ToolArgs) (any, error) {
			rows, err := core.P.DB.Query(`SELECT h.id,h.challenge_id,coalesce(c.name,''),h.session_id,h.version,
 h.question,h.evidence,h.status,h.created_ms
 FROM human_requests h LEFT JOIN challenges c ON c.id=h.challenge_id
 WHERE h.status='waiting' ORDER BY h.created_ms,h.id`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			out := []humanRequest{}
			for rows.Next() {
				var x humanRequest
				if err := rows.Scan(&x.ID, &x.ChallengeID, &x.Challenge, &x.SessionID, &x.Version, &x.Question, &x.Evidence, &x.Status, &x.CreatedMS); err != nil {
					return nil, err
				}
				out = append(out, x)
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return map[string]any{"count": len(out), "requests": out}, nil
		},
	)
}

func (r *Runtime) answerUserHelpTool(core *runtime.Engine) tool.CoreTool {
	return runtime.NewTool(
		"answer_user_help",
		"手动项目专属：把用户在直聊中给出的真实回答回传给等待中的求助会话。只能在本轮是真实用户消息时调用；不能自己编造答案或把系统/成员消息当作用户回答。",
		[]runtime.ToolField{
			runtime.TextField("request_id", "", false),
			runtime.TextField("answer", "", false),
		},
		func(a runtime.ToolArgs) (any, error) {
			return core.AnswerUserHelp(a["request_id"], a["answer"])
		},
	)
}

func (r *Runtime) dismissUserHelpTool(core *runtime.Engine) tool.CoreTool {
	return runtime.NewTool(
		"dismiss_user_help",
		"手动项目专属：用户表示无法回答或暂不处理时，关闭该求助并让成员恢复。填写原因便于成员理解。",
		[]runtime.ToolField{
			runtime.TextField("request_id", "", false),
			runtime.TextField("reason", "可选，用户无法回答或暂不处理的原因。", true),
		},
		func(a runtime.ToolArgs) (any, error) {
			return core.DismissUserHelp(a["request_id"], a["reason"])
		},
	)
}

func (r *Runtime) provideEnvironmentTool(core *runtime.Engine) tool.CoreTool {
	return runtime.NewTool(
		"provide_environment",
		"手动项目专属且只在真实用户直聊回合提供：用户在对话中明确给出容器地址、连接信息或启动授权后，把 env 原文写入该题的 primary 环境槽位并恢复等待会话。环境更新不会生成新的材料版本，也不会新建 Command；不要自行编造环境或替用户启动。",
		[]runtime.ToolField{
			runtime.TextField("challenge_id", "", false),
			runtime.TextField("environment", "", false),
		},
		func(a runtime.ToolArgs) (any, error) {
			return core.ProvideEnvironment(a["challenge_id"], a["environment"])
		},
	)
}

func (r *Runtime) recordFlagVerdictTool(core *runtime.Engine, userText string) tool.CoreTool {
	return runtime.NewTool(
		"record_flag_verdict",
		"仅在 Manual 项目中使用：用户在本轮直聊里明确告知某个候选 Flag 已通过或未通过时，按用户原意记录人工判定。先核对具体 flag_id；内部回报、平台事件或模型推测不能作为人工判定。只有用户明确表示整题已经全部完成时，才把 is_completed 设为 true。",
		[]runtime.ToolField{
			runtime.TextField("flag_id", "", false),
			runtime.ChoiceField("status", "", "accepted", "rejected"),
			runtime.TextField("is_completed", "仅 accepted 时有效；用户明确确认整题全部完成才填 true。可选 true 或 false。", true),
		},
		func(a runtime.ToolArgs) (any, error) {
			completedText := a["is_completed"]
			if completedText != "" && completedText != "true" && completedText != "false" {
				return nil, errors.New("is_completed 只能是 true 或 false")
			}
			return r.recordManualFlagVerdict(
				core,
				a["flag_id"],
				a["status"],
				latestDirectUserText(core, userText),
				completedText == "true",
			)
		},
	)
}

func latestDirectUserText(core *runtime.Engine, fallback string) string {
	if core == nil || core.P == nil || core.P.Info.MainID == "" {
		return fallback
	}
	var text string
	err := core.P.DB.QueryRow(`SELECT message FROM turns
 WHERE session_id=? AND
  (status='running' OR
   status='delivered' AND id>coalesce((SELECT max(id) FROM turns WHERE session_id=? AND status='running'),0))
  AND (request_key GLOB 'user:*' OR request_key GLOB 'upload:*')
 ORDER BY id DESC LIMIT 1`, core.P.Info.MainID, core.P.Info.MainID).Scan(&text)
	if err != nil || strings.TrimSpace(text) == "" {
		return fallback
	}
	return text
}

func normalizeConfirmationText(text string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(text))), " ")
}

func hasConfirmationWord(text, word string) bool {
	if word == "" {
		return false
	}
	if word[0] >= 0x80 {
		return strings.Contains(text, word)
	}
	for _, candidate := range strings.FieldsFunc(text, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '\'')
	}) {
		if candidate == word {
			return true
		}
	}
	return false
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

func (r *Runtime) recordManualFlagVerdict(core *runtime.Engine, flagID, status, userText string, completed bool) (map[string]any, error) {
	if core == nil || core.P == nil {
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
	flags, err := core.P.CurrentFlags()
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
		receiptBytes, marshalErr := json.Marshal(map[string]any{
			"status": strings.ToLower(status), "source": "user", "recorded_ms": time.Now().UnixMilli(),
		})
		if marshalErr != nil {
			return nil, marshalErr
		}
		if err := core.P.SetFlagStatus(f.ID, status, string(receiptBytes)); err != nil {
			return nil, err
		}
		var progress project.FlagProgress
		var hasProgress bool
		if status == "ACCEPTED" {
			c, err := core.P.Challenge(f.ChallengeID)
			if err != nil {
				return nil, err
			}
			loaded, progressErr := core.P.FlagProgress(c.ID, c.Version)
			if progressErr != nil && !errors.Is(progressErr, sql.ErrNoRows) {
				return nil, progressErr
			}
			hasProgress = progressErr == nil
			progress = loaded
			accepted, err := core.P.AcceptedFlagCount(c.ID, c.Version)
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
			if _, err = core.P.SetFlagProgress(progress); err != nil {
				return nil, err
			}
			hasProgress = true
		}
		complete, completeErr := manualChallengeComplete(r, core, f.ChallengeID, progress, hasProgress)
		if completeErr != nil {
			return nil, completeErr
		}
		return map[string]any{"flag_id": f.ID, "challenge_id": f.ChallengeID, "status": status,
			"updated": true, "is_completed": complete}, nil
	}
	if !flagFound {
		return nil, errors.New("当前版本没有该候选 Flag")
	}
	return nil, errors.New("无法记录该候选判定")
}

func manualChallengeComplete(r *Runtime, core *runtime.Engine, challengeID string, progress project.FlagProgress, hasProgress bool) (bool, error) {
	c, err := core.P.Challenge(challengeID)
	if err != nil {
		return false, err
	}
	accepted, err := core.P.AcceptedFlagCount(c.ID, c.Version)
	if err != nil {
		return false, err
	}
	if !hasProgress {
		var progressErr error
		progress, progressErr = core.P.FlagProgress(c.ID, c.Version)
		if errors.Is(progressErr, sql.ErrNoRows) {
			return false, nil
		}
		if progressErr != nil {
			return false, progressErr
		}
	}
	return r.Completed(core, &progress, accepted), nil
}
