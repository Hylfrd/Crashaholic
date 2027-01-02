package auto

import (
	"context"
	"errors"
	"strconv"
	"strings"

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
	out = append(out, r.configTools(core)...)
	return out
}

func (r *Runtime) RoleTools(core *runtime.Engine, s project.Session) []tool.CoreTool {
	if core == nil || s.Role != "command" {
		return nil
	}
	return []tool.CoreTool{runtime.NewTool(
		"request_container_extension",
		"第一轮容器到期前最后 3 分钟内，由本题 Command 申请一次有证据的短续期（60-180 秒）。completed 写已经完成并验证到哪一步，remaining_step 写只剩哪个具体动作，evidence 可填产物/共享路径。宿主自动批准或拒绝，不询问用户；每题最多一次，第二轮攻坚租约不能续期。没有明确收尾证据时不要调用。",
		[]runtime.ToolField{
			runtime.TextField("completed", "已完成的阶段与可核对证据。", false),
			runtime.TextField("remaining_step", "剩余的具体动作；不能是泛泛的‘再探索一下’。", false),
			runtime.IntegerField("requested_seconds", "申请续期秒数，范围 60-180。", 60, 180, false),
			runtime.TextField("evidence", "可选：共享路径、artifact、checkpoint 或其他可核对证据引用。", true),
		},
		func(a runtime.ToolArgs) (any, error) {
			seconds, err := strconv.ParseInt(strings.TrimSpace(a["requested_seconds"]), 10, 64)
			if err != nil {
				return nil, errors.New("requested_seconds 必须是整数")
			}
			return core.RequestContainerExtension(s.ID, seconds, a["completed"], a["remaining_step"], a["evidence"])
		},
	)}
}

func (r *Runtime) MainEdits(core *runtime.Engine, _ project.Session, _ string, userText, turnKey string) []tool.CoreTool {
	return nil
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
