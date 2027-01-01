package runtime

import (
	"context"
	"errors"
	"strings"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

func (r *Engine) execute(ctx context.Context, s project.Session, cfg agent.Config, profile string, q pendingTurn) {
	defer r.wg.Done()
	runCtx, stopTurn := context.WithCancelCause(ctx)
	defer stopTurn(nil)
	helperState := &helperTurnResult{}
	before, err := r.publication(s)
	var result string
	var attemptedPublication bool
	recordTool := func(a agent.ToolActivity) {
		if isHelperRole(s.Role) && a.Status == "failed" && helperPolicyError(errors.New(a.Result)) {
			helperState.set("refused", a.Result, a.Result)
			stopTurn(errHelperPolicyRefused)
		}
		if a.Status == "running" && a.Name == "publish_writeup" {
			attemptedPublication = true
		}
		if err := r.recordTool(s, q.preview, a); err != nil {
			r.mainEvent("storage_error", s, "工具活动保存失败")
		}
	}
	retryExhausted := false
	if err == nil {
		basePrompt := r.prompt(s)
		emit := func(kind, detail string) {
			switch kind {
			case "visible_delta":
				q.preview.observe(kind, detail)
			case "tool_use":
				recordTool(agent.ToolActivity{Name: detail, Status: "running"})
			case "tool_result":
				recordTool(agent.ToolActivity{Name: detail, Status: "completed"})
			case "usage":
				r.mainEvent(kind, s, detail)
			}
		}
		makeTurn := func(retry int) agent.LocalTurn {
			prompt, message := basePrompt, q.msg
			if q.resuming {
				message = "[暂停已解除] 先核对已有记录，接续暂停前的分工，避免重复操作。原消息：" + q.msg
			}
			if retry > 0 {
				message = "[宿主重试] 上次执行失败。先核对历史与工具结果，继续原任务，避免重复操作。原消息：" + q.msg
				prompt += "\n本轮是宿主对同一任务的失败自动续跑，不是新任务，也不扩大授权。先核对已有记录与工具结果，继续原任务；不要重复已完成的副作用操作。"
			}
			tools := r.tools(s)
			if isHelperRole(s.Role) {
				tools = append(tools, helperResultTool(stopTurn, helperState))
			}
			return agent.LocalTurn{
				ID: s.ID, Role: s.Role, WorkDir: s.WorkDir, TranscriptDir: s.TranscriptDir,
				Message: message, Prompt: prompt,
				Tools: tools, Inbox: r.turnInbox(s, q),
				OnTool: recordTool, Emit: emit,
			}
		}
		first := true
		result, err, retryExhausted = r.runAttempts(runCtx, s, q.preview,
			func() (agent.Config, string, error) {
				if first {
					first = false
					return cfg, profile, nil
				}
				return r.modelAssignment(s, q.profile)
			}, func(ctx context.Context, attemptCfg agent.Config, attemptProfile string, retry int) (string, error) {
				return r.runTurn(ctx, attemptCfg, makeTurn(retry), s, q.key, attemptProfile)
			})
	}
	if err := r.finishTools(q.preview); err != nil {
		r.mainEvent("storage_error", s, "未完成的工具状态保存失败")
	}
	status := "completed"
	refused := isHelperRole(s.Role) && errors.Is(context.Cause(runCtx), errHelperPolicyRefused)
	stateStatus, stateAnswer, stateReason := helperState.result()
	switch {
	case refused:
		status, result = "policy_refused", stateAnswer
		if result == "" {
			result = stateReason
		}
	case err != nil:
		status = "failed"
		result = err.Error()
		var incomplete *agent.TurnIncompleteError
		if errors.As(err, &incomplete) && !retryExhausted {
			status = incomplete.Status
			if status == "waiting" {
				result = incomplete.Detail
			}
		} else if errors.Is(err, agent.ErrIncompleteRun) && !retryExhausted {
			status = "interrupted"
		}
		if isHelperRole(s.Role) && helperPolicyError(err) {
			status = "policy_refused"
		}
	case isHelperRole(s.Role):
		if stateStatus == "needs_context" {
			status = "needs_context"
		}
		if result == "" && stateAnswer != "" {
			result = stateAnswer
		}
		if stateStatus == "needs_context" && result == "" {
			result = stateReason
		}
		if helperRefusalText(result) || (stateStatus == "refused" && !refused) {
			status = "policy_refused"
		}
	}
	r.mu.Lock()
	defer func() {
		r.active[s.ID].cancel(nil)
		delete(r.active, s.ID)
		r.mu.Unlock()
		pulse(r.wake)
	}()
	if !refused && runCtx.Err() != nil {
		status = "cancelled"
		result = "本轮已停止。"
		if r.ctx.Err() != nil {
			status = "interrupted"
			result = "项目已关闭，本轮中断。未重放原请求。"
		} else if errors.Is(context.Cause(runCtx), agent.AbortPausedByUser) {
			status = "paused"
			result = "项目或本题已暂停。"
		} else if st, e := r.control(s.ChallengeID); e == nil {
			switch st.Reason {
			case "complete":
				result = "本题已通过，结束本轮。"
			case "stopped":
				result = "本题已停止。"
			}
		}
	}
	if s.Role == "writeup" && ctx.Err() == nil {
		after, e := r.publication(s)
		switch {
		case e != nil:
			status, result = "failed", e.Error()
		case after != "" && after != before:
			status, result = "completed", "报告已发布。"
		case status == "completed" && attemptedPublication:
			status, result = "failed", "未找到本轮有效发布记录，请核对候选、材料版本和发布错误。"
		case status == "completed":
			status, result = "unpublished", "报告未发布。请补充依据或让 Main 通知本会话修订。"
		}
	}
	end := project.TurnEnd{Status: status, Result: result}
	if err := r.routeOutcome(s, q.id, &end); err != nil {
		r.mainEvent("dispatch_error", s, err.Error())
	}
	if err := r.P.FinishTurn(s, q.id, end); err != nil {
		r.mainEvent("storage_error", s, err.Error())
	} else {
		if err := r.settleSolverAssignment(s, status); err != nil {
			r.mainEvent("storage_error", s, err.Error())
		}
		if isHelperRole(s.Role) {
			if err := r.finishHelperCall(q.id, status, result); err != nil {
				r.mainEvent("storage_error", s, err.Error())
			}
		}
		if strings.HasPrefix(q.key, platformEventTurnPrefix) {
			if err := r.reconcilePlatformEvents(); err != nil {
				r.mainEvent("storage_error", s, err.Error())
			}
		}
	}
}
