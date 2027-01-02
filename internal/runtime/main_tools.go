package runtime

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

// Project configuration belongs to the operator, never a model turn.
func (r *Engine) mainTools(s project.Session) []tool.CoreTool {
	out := r.CoreMainTools(s)
	if controller, ok := r.mainController(); ok {
		return append(out, controller.MainTools(r, s)...)
	}
	if r.P.Info.Mode == "manual" {
		out = append(out, r.listHumanRequests())
	}
	if r.redeemHintAvailable() {
		out = append(out, r.redeemHintTool())
	}
	return out
}

// CoreMainTools are capability-independent Main tools shared by every mode.
func (r *Engine) CoreMainTools(s project.Session) []tool.CoreTool {
	out := append(r.mainReads(), r.inboxTools()...)
	out = append(out, r.messenger(s), r.receiptTool(), r.listUploadsTool())
	out = append(out,
		spec("defer_challenge", "把一道题可靠地排到后面并持久化恢复意图。condition=queue_idle 表示其他可运行题目没有运行中或排队回合后自动恢复；condition=explicit 表示保持暂停直到显式恢复。用于用户明确说“排后、暂缓以后再跑、先让别的题优先”，不要仅用一次 pause 后依赖对话记忆。", []field{
			{name: "challenge_id"},
			choice("condition", "queue_idle", "explicit"),
			{name: "detail", optional: true, description: "原始要求与恢复说明。"},
		}, func(a args) (any, error) {
			return r.DeferChallenge(a["challenge_id"], a["condition"], a["detail"])
		}),
		spec("environment_reset", "修复一道题的 primary 环境槽位：清空错误/失效连接、释放该题活动租约并把当前版本重新放回环境队列。只影响指定题；不会停其他题，也不会把别的 observation 写入本题。平台绑定来自当前项目。", []field{
			{name: "challenge_id", description: "本地题目 ID 或当前平台 external_id。"},
			{name: "reason", optional: true, description: "真实的重置原因。"},
		}, func(a args) (any, error) {
			o, err := r.Options()
			if err != nil {
				return nil, err
			}
			return r.ResetEnvironment(o.Server, a["challenge_id"], a["reason"])
		}),
	)
	out = append(out, r.accessSettingsGetTool())
	out = append(out, r.adapterTools()...)
	out = append(out, r.vpnTools()...)
	if r.submitFlagAvailable() {
		out = append(out, r.submitFlagTool(s))
	}
	if r.materialStatusAvailable() {
		out = append(out, r.materialStatusTool())
	}
	return out
}

// Only direct user turns can change local materials or conversation switches.
func (r *Engine) mainEdits(server, userText, turnKey string) []tool.CoreTool {
	out := r.CoreMainEdits(server, userText)
	if controller, ok := r.mainController(); ok {
		return append(out, controller.MainEdits(r, project.Session{}, server, userText, turnKey)...)
	}
	if r.P.Info.Mode == "auto" {
		out = append(out, r.autoScheduleTool(userText, turnKey))
	} else {
		out = append(out, r.recordFlagVerdictTool(userText), r.answerUserHelpTool(), r.dismissUserHelpTool(), r.provideEnvironmentTool())
	}
	return out
}

// CoreMainEdits are operator-authorized edits available in both modes.
func (r *Engine) CoreMainEdits(server, userText string) []tool.CoreTool {
	out := []tool.CoreTool{
		r.conversationCreateTool(server, userText, "", nil),
		spec("conversation_control", "按用户要求管理单题，action 为 pause、resume、start 或 cancel。detail 填原因或补充信息。", []field{{name: "challenge_id"}, choice("action", "pause", "resume", "start", "cancel"), {name: "detail", optional: true}}, func(a args) (any, error) {
			if err := r.ControlChallenge(a["challenge_id"], a["action"], a["detail"]); err != nil {
				return nil, err
			}
			return r.conversationGet(a)
		}),
		r.conversationUpdateTool("", nil),
	}
	return out
}

func (r *Engine) autoScheduleTool(userText, turnKey string) tool.CoreTool {
	return spec("contest_schedule",
		"手动控制当前自动项目的赛程：start 可提前开赛，stop 可立即关赛，手动状态会覆盖当前时间窗。用户提出请求时，本轮先传 confirmation=\"request\" 登记意图，再向用户说明影响并询问是否确认；只能在下一条用户消息中、用户明确同意后传 confirmation=\"user_confirmed\"。关赛不会中断正在进行的 Main 对话。",
		[]field{
			choice("action", "start", "stop"),
			{name: "confirmation", choices: []string{"request", "user_confirmed"}, optional: true, description: "首次请求传 request；收到用户明确确认后的下一轮传 user_confirmed。"},
		},
		func(a args) (any, error) {
			action := a["action"]
			confirmation := a["confirmation"]
			if confirmation == "" || confirmation == "request" {
				r.confirmMu.Lock()
				r.pendingSched = pendingScheduleConfirmation{
					action: action,
					text:   normalizeConfirmationText(userText),
					key:    turnKey,
					at:     time.Now(),
				}
				r.confirmMu.Unlock()
				return map[string]any{
					"action": action, "status": "confirmation_required", "changed": false,
					"message": "尚未调整赛程。请向用户说明影响并询问是否确认；收到下一条用户消息的明确同意后，再传 confirmation=user_confirmed。",
				}, nil
			}
			r.confirmMu.Lock()
			pending := r.pendingSched
			if pending.action != action || pending.at.IsZero() || time.Since(pending.at) > 10*time.Minute {
				r.confirmMu.Unlock()
				return nil, errors.New("尚未发起本次赛程确认，或确认已过期；请先传 confirmation=request 并询问用户")
			}
			sameTurn := turnKey != "" && turnKey == pending.key
			if turnKey == "" || pending.key == "" {
				sameTurn = normalizeConfirmationText(userText) == pending.text
			}
			if sameTurn {
				r.confirmMu.Unlock()
				return nil, errors.New("不能在发起询问的同一轮里完成变更；请等待用户下一条明确确认")
			}
			if !explicitScheduleConfirmation(userText, action) {
				r.confirmMu.Unlock()
				return nil, errors.New("当前用户消息没有明确确认开启或关闭赛程；请先询问用户并等待回复")
			}
			r.pendingSched = pendingScheduleConfirmation{}
			r.confirmMu.Unlock()
			if action == "start" {
				if err := r.PauseFromUI(false); err != nil {
					return nil, err
				}
			} else {
				if err := r.PauseFromUI(true); err != nil {
					return nil, err
				}
			}
			snapshot, err := r.AutoWorkSnapshot()
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"action": action, "status": "changed", "changed": true, "in_window": snapshot.InWindow,
			}, nil
		})
}

type pendingScheduleConfirmation struct {
	action string
	text   string
	key    string
	at     time.Time
}

func (r *Engine) clearPendingSchedule() {
	r.confirmMu.Lock()
	r.pendingSched = pendingScheduleConfirmation{}
	r.confirmMu.Unlock()
	r.clearApplicationConfirmations()
}

func normalizeConfirmationText(text string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(text))), " ")
}

func explicitScheduleConfirmation(text, action string) bool {
	lower := normalizeConfirmationText(text)
	if lower == "" {
		return false
	}
	for _, marker := range []string{"?", "？", "是否", "要不要", "能不能", "可不可以", "行不行", "好不好"} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	if strings.HasSuffix(lower, "吗") || strings.HasSuffix(lower, "么") {
		return false
	}
	for _, denied := range []string{"不可以", "不行", "不好", "不要", "不用", "不必", "无需", "拒绝", "先别", "别开", "别关", "别启动", "别停止", "不开启", "不启动", "不开赛", "不关闭", "不停止", "取消", "算了", "暂时不", "先不", "don't", "do not"} {
		if strings.Contains(lower, denied) {
			return false
		}
	}
	for _, word := range []string{"no", "not", "nope", "never", "cancel"} {
		if hasConfirmationWord(lower, word) {
			return false
		}
	}
	if action == "start" && strings.Contains(lower, "不要开") || action == "stop" && strings.Contains(lower, "不要关") {
		return false
	}
	opposite := []string{"停止", "关闭", "关赛", "stop"}
	if action == "start" {
		opposite = []string{"停止", "关闭", "关赛", "stop"}
	} else {
		opposite = []string{"启动", "开启", "开赛", "开始", "start"}
	}
	for _, word := range opposite {
		if hasConfirmationWord(lower, word) {
			return false
		}
	}
	for _, common := range []string{"确认", "确定", "同意", "是的", "好的", "可以", "没问题", "开吧", "关吧"} {
		if strings.Contains(lower, common) {
			return true
		}
	}
	for _, word := range []string{"confirm", "yes", "ok", "okay"} {
		if hasConfirmationWord(lower, word) {
			return true
		}
	}
	var words []string
	if action == "start" {
		words = []string{"开启", "开赛", "启动", "开始", "start"}
	} else {
		words = []string{"关闭", "关赛", "停止", "stop"}
	}
	for _, word := range words {
		if hasConfirmationWord(lower, word) {
			return true
		}
	}
	return false
}

func hasConfirmationWord(text, word string) bool {
	if word == "" {
		return false
	}
	if word[0] >= 0x80 {
		return strings.Contains(text, word)
	}
	for _, field := range strings.FieldsFunc(text, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '\'')
	}) {
		if field == word {
			return true
		}
	}
	return false
}

// A turn receives one capability snapshot, regardless of how the project
// was created. Internal reports never acquire the operator's edit tools.
func (r *Engine) mainTurnTools(o Options, direct bool, userText, turnKey string) []tool.CoreTool {
	out := r.coreMainTurnTools(direct, userText, turnKey)
	if direct {
		out = append(out, r.CoreMainEdits(o.Server, userText)...)
		if controller, ok := r.mainController(); ok {
			out = append(out, controller.MainEdits(r, project.Session{}, o.Server, userText, turnKey)...)
		} else if r.P.Info.Mode == "auto" {
			out = append(out, r.autoScheduleTool(userText, turnKey))
		} else {
			out = append(out, r.recordFlagVerdictTool(userText), r.answerUserHelpTool(), r.dismissUserHelpTool(), r.provideEnvironmentTool())
		}
	}
	if controller, ok := r.mainController(); ok {
		return append(out, controller.MainTurnTools(r, project.Session{}, o, direct, userText, turnKey)...)
	}
	if r.P.Info.Mode == "auto" && strings.HasPrefix(turnKey, "auto:admit:") && r.admissionGate() != nil {
		out = append(out, spec("wait_for_environment",
			"自动接题批次中，确认候选必须先启动容器环境，但平台当前没有可用环境配额时调用。该候选项会进入“等待环境”状态，不再按冷却时间重复派发；环境容量发生变化后再恢复补题。",
			fields("external_id"), func(a args) (any, error) {
				gate := r.admissionGate()
				if gate == nil {
					return nil, errors.New("自动接题协调器未运行")
				}
				if strings.TrimSpace(o.Server) == "" {
					return nil, errors.New("当前项目没有绑定平台")
				}
				externalID := strings.TrimSpace(a["external_id"])
				if externalID == "" {
					return nil, errors.New("external_id 不能为空")
				}
				if err := gate.WaitForEnvironment(o.Server, externalID, turnKey); err != nil {
					return nil, err
				}
				return map[string]any{
					"external_id": externalID,
					"status":      ReasonWaitingEnvironment,
				}, nil
			}))
	}
	if r.P.Info.Mode == "auto" {
		if strings.HasPrefix(turnKey, "auto:env:") {
			out = append(out, r.environmentStartFailedTool(o.Server))
		}
		// environment_ready is an idempotent status/repair check. It is useful
		// after a lease, release, or environment notification, so do not make
		// its name disappear outside one narrow turn type.
		if r.runOpen(o) {
			out = append(out, r.environmentReadyTool(o.Server))
		}
	}
	return out
}

func (r *Engine) coreMainTurnTools(direct bool, userText, turnKey string) []tool.CoreTool {
	out := []tool.CoreTool{r.accessSettingsUpdateTool(direct, userText, turnKey)}
	if r.helperGrantAvailable() {
		out = append(out, r.grantHelperCallsTool(direct, userText, turnKey))
	}
	return out
}

// ExplicitUserConfirmation accepts only a direct affirmative reply. It is
// shared by Main configuration edits: credentials, Auto settings and other
// host-owned changes that must ask the operator first.
func ExplicitUserConfirmation(text string) bool {
	lower := normalizeConfirmationText(text)
	if lower == "" || strings.ContainsAny(lower, "?？") || strings.Contains(lower, "吗") ||
		strings.Contains(lower, "是否") || strings.Contains(lower, "能不能") ||
		strings.Contains(lower, "要不要") || strings.Contains(lower, "可不可以") {
		return false
	}
	for _, negative := range []string{
		"不可以", "不行", "不好", "不要", "不用", "不必", "拒绝", "先别", "取消", "算了",
		"不同意", "不批准", "不允许", "暂时不", "先不", "don't", "do not", "deny", "reject",
	} {
		if strings.Contains(lower, negative) {
			return false
		}
	}
	for _, word := range []string{"no", "not", "nope", "never", "cancel"} {
		if hasConfirmationWord(lower, word) {
			return false
		}
	}
	for _, common := range []string{"确认", "确定", "同意", "批准", "可以", "没问题", "好的"} {
		if strings.Contains(lower, common) {
			return true
		}
	}
	for _, word := range []string{"confirm", "confirmed", "approve", "approved", "allow", "yes", "ok", "okay"} {
		if hasConfirmationWord(lower, word) {
			return true
		}
	}
	return false
}

func (r *Engine) listUploadsTool() tool.CoreTool {
	return spec("list_uploads", "列出 Main 已持久化的上传批次及其文件（不读取大文件正文）。后续轮可用返回的 upload_ref 调用 conversation_create 或 conversation_update；平台题的补充进入独立本地层。", nil, func(a args) (any, error) {
		main, err := r.P.Session(r.P.Info.MainID)
		if err != nil {
			return nil, err
		}
		batches, err := r.P.ListUploads(main)
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0, len(batches))
		for _, batch := range batches {
			files := make([]map[string]any, 0, len(batch.Files))
			for _, f := range batch.Files {
				files = append(files, map[string]any{
					"name": f.Name, "size": f.Size, "sha256": f.SHA256,
					"image": f.IsImage,
				})
			}
			out = append(out, map[string]any{
				"upload_ref": batch.ID, "created_ms": batch.CreatedMS,
				"consumed": batch.Consumed, "total_bytes": batch.TotalBytes,
				"files": files,
			})
		}
		return map[string]any{"count": len(out), "uploads": out}, nil
	})
}

func describeUploads(files []project.Upload) string {
	parts := make([]string, 0, len(files))
	for _, f := range files {
		parts = append(parts, fmt.Sprintf("%s (%d B)", f.Name, f.Size))
	}
	return strings.Join(parts, ", ")
}
