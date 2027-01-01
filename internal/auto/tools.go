package auto

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
)

func (r *Runtime) MainTools(core *runtime.Engine, _ project.Session) []tool.CoreTool {
	if core == nil {
		return nil
	}
	out := []tool.CoreTool{runtime.NewTool(
		"container_board",
		"读取自动项目的容器资源板：容量、活动/回收中的容器、待分配请求、Ready/Explore、平台槽位状态和未经验证的健康标记。只读，不改变分配。",
		nil,
		func(runtime.ToolArgs) (any, error) {
			o, err := core.Options()
			if err != nil {
				return nil, err
			}
			return core.EnvironmentBoard(o.Server)
		},
	), runtime.NewTool(
		"container_allocate",
		"执行 Main 的容器分配决定。把一个已排队题目分配为 starting；名额已满时可省略 replace_challenge_id 并等待，或指定一个 Explore 占用题，在旧容器清理完成后自动把名额交给新题。Runtime 不会替你选择题目。",
		[]runtime.ToolField{
			runtime.TextField("challenge_id", "要分配容器的本地题目 ID。", false),
			runtime.TextField("replace_challenge_id", "可选：要释放并让出名额的当前占用题目 ID。", true),
		},
		func(a runtime.ToolArgs) (any, error) {
			o, err := core.Options()
			if err != nil {
				return nil, err
			}
			return core.AllocateEnvironment(o.Server, a["challenge_id"], a["replace_challenge_id"])
		},
	), runtime.NewTool(
		"container_release",
		"释放 Main 指定的一个活动容器名额。Runtime 会进入 releasing、通知平台清理并保持原题排队；清理完成前不会把名额重复分给别题。",
		[]runtime.ToolField{
			runtime.TextField("challenge_id", "要释放容器的本地题目 ID。", false),
			runtime.TextField("reason", "可选：释放原因。", true),
		},
		func(a runtime.ToolArgs) (any, error) {
			o, err := core.Options()
			if err != nil {
				return nil, err
			}
			return core.ReleaseEnvironment(o.Server, a["challenge_id"], a["reason"])
		},
	)}
	if core.HintAvailable() {
		out = append(out, runtime.NewTool(
			"hint_board",
			"只读查看付费 Hint 的机会成本事实：本题分数与 Flag 进度、Hint 成本类型/数值/作用范围、已用次数、剩余比赛时间、环境状态、容器容量、其他可处理题目和项目分数汇总。它不替 Main 决定是否兑换，也不预测解题时长。",
			[]runtime.ToolField{runtime.TextField("challenge_id", "本地题目 ID 或平台题号。", false)},
			func(a runtime.ToolArgs) (any, error) {
				return core.HintBoard(a["challenge_id"])
			},
		))
		out = append(out, runtime.NewContextTool(
			"redeem_hint",
			"由 Runtime 兑换一道题的平台 Hint 并记录实际返回。仅在判断 Hint 能解除当前关键不确定性、且潜在扣分值得时调用；同一个未知结果不要自动重试。首次使用前若尚未绑定，先用 discover_contest 查看真实 schema，再调用 bind_hint_request；conversation_get 可查看 hints_used 和 hint_limit。",
			[]runtime.ToolField{
				runtime.TextField("challenge_id", "本地题目 ID 或平台题号。", false),
				runtime.TextField("reason", "为什么此刻值得兑换 Hint。", false),
			},
			func(ctx context.Context, a runtime.ToolArgs) (any, error) {
				return core.RedeemHint(ctx, a["challenge_id"], a["reason"])
			},
		))
	}
	return out
}

func (r *Runtime) RoleTools(*runtime.Engine, project.Session) []tool.CoreTool {
	return nil
}

func (r *Runtime) MainEdits(core *runtime.Engine, _ project.Session, _ string, userText, turnKey string) []tool.CoreTool {
	if core == nil {
		return nil
	}
	return []tool.CoreTool{r.contestScheduleTool(core, userText, turnKey)}
}

func (r *Runtime) MainTurnTools(core *runtime.Engine, _ project.Session, o runtime.Options, _ bool, _ string, turnKey string) []tool.CoreTool {
	if core == nil {
		return nil
	}
	if strings.HasPrefix(turnKey, "auto:admit:") && r.coordinator != nil {
		return []tool.CoreTool{runtime.NewTool(
			"wait_for_environment",
			"自动接题批次中，确认候选必须先启动容器环境，但平台当前没有可用环境配额时调用。该候选项会进入“等待环境”状态，不再按冷却时间重复派发；环境容量发生变化后再恢复补题。",
			[]runtime.ToolField{
				runtime.TextField("external_id", "平台题目 ID。", false),
			},
			func(a runtime.ToolArgs) (any, error) {
				if strings.TrimSpace(o.Server) == "" {
					return nil, errors.New("当前项目没有绑定平台")
				}
				externalID := strings.TrimSpace(a["external_id"])
				if externalID == "" {
					return nil, errors.New("external_id 不能为空")
				}
				if err := r.coordinator.WaitForEnvironment(o.Server, externalID, turnKey); err != nil {
					return nil, err
				}
				return map[string]any{
					"external_id": externalID,
					"status":      runtime.ReasonWaitingEnvironment,
				}, nil
			},
		)}
	}
	if strings.HasPrefix(turnKey, "auto:env:") {
		return []tool.CoreTool{
			runtime.NewTool(
				"environment_start_failed",
				"仅在收到宿主环境调度消息后使用：当真实平台工具明确显示环境配额仍被占用或启动失败时，报告 external_id 和真实原因。调度器会释放本租约并安排重试；不要自行换题或重复启动。",
				[]runtime.ToolField{
					runtime.TextField("external_id", "平台题目 ID。", false),
					runtime.TextField("reason", "平台返回的真实失败原因。", false),
				},
				func(a runtime.ToolArgs) (any, error) {
					return core.EnvironmentStartFailed(o.Server, a["external_id"], a["reason"])
				},
			),
			runtime.NewTool(
				"environment_ready",
				"仅在收到宿主环境调度消息后使用：若已用 challenge_from_observation 在同一 external_id 登记 environment，可确认 primary 环境槽位是否就绪。槽位尚未写入时返回 pending，不要伪造 ready。",
				[]runtime.ToolField{
					runtime.TextField("external_id", "平台题目 ID。", false),
				},
				func(a runtime.ToolArgs) (any, error) {
					return core.EnvironmentReady(o.Server, a["external_id"])
				},
			),
		}
	}
	return nil
}

type pendingScheduleConfirmation struct {
	action string
	text   string
	key    string
	at     time.Time
}

func (r *Runtime) contestScheduleTool(core *runtime.Engine, userText, turnKey string) tool.CoreTool {
	return runtime.NewTool(
		"contest_schedule",
		"手动控制当前自动项目的赛程：start 可提前开赛，stop 可立即关赛，手动状态会覆盖当前时间窗。用户提出请求时，本轮先传 confirmation=\"request\" 登记意图，再向用户说明影响并询问是否确认；只能在下一条用户消息中、用户明确同意后传 confirmation=\"user_confirmed\"。关赛不会中断正在进行的 Main 对话。",
		[]runtime.ToolField{
			runtime.ChoiceField("action", "要调整的赛程动作。", "start", "stop"),
			runtime.OptionalChoiceField("confirmation", "首次请求传 request；收到用户明确确认后的下一轮才传 user_confirmed。", "request", "user_confirmed"),
		},
		func(a runtime.ToolArgs) (any, error) {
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
				if err := core.PauseFromUI(false); err != nil {
					return nil, err
				}
			} else {
				if err := core.PauseFromUI(true); err != nil {
					return nil, err
				}
			}
			snapshot, err := core.AutoWorkSnapshot()
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"action": action, "status": "changed", "changed": true, "in_window": snapshot.InWindow,
			}, nil
		},
	)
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
