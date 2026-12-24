package runtime

import (
	"context"
	"errors"
	"strings"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
)

func (r *Runtime) execute(ctx context.Context, s project.Session, cfg agent.Config, q pendingTurn) {
	defer r.wg.Done()
	before, err := r.publication(s)
	var result string
	var attemptedPublication bool
	recordTool := func(a agent.ToolActivity) {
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
		preserveObjective := false
		if agent.RequiresResearchMemory(s.Role) {
			origin, _, _ := strings.Cut(q.key, ":")
			switch origin {
			case "user", "upload":
				switch strings.ToLower(strings.Trim(strings.TrimSpace(q.msg), "。.!！ ")) {
				case "继续", "继续吧", "continue", "resume":
					preserveObjective = true
				default:
					basePrompt += "\n本轮是用户直接输入。仅在用户明确修正时更新原目标与验收条件。"
				}
			case "intake", "assignment", "command":
				basePrompt += "\n本轮是本版收题或上级委派，仅在项目原有范围内处理。"
			default:
				preserveObjective = true
			}
			if preserveObjective {
				basePrompt += "\n本轮是续接或内部消息，沿用已有目标。不要向 research_record 传 objective 或 completion_criteria。确认正式改派后以新记录为准。"
			}
		}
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
		var evidenceStart uint64
		makeTurn := func(retry int) agent.LocalTurn {
			prompt, message, preserve := basePrompt, q.msg, preserveObjective
			if q.resuming || retry > 0 {
				preserve = true
			}
			if q.resuming {
				message = "[暂停已解除] 先核对已有记录，接续暂停前的分工，避免重复操作。原消息：" + q.msg
			}
			if retry > 0 {
				message = "[宿主重试] 上次执行失败。先核对历史与工具结果，继续原任务，避免重复操作。原消息：" + q.msg
				prompt += "\n本轮是宿主对同一任务的失败自动续跑，不是新任务，也不扩大授权。先核对已有记录与工具结果，继续原任务；不要重复已完成的副作用操作。"
				preserve = true
			}
			return agent.LocalTurn{
				ID: s.ID, Role: s.Role, WorkDir: s.WorkDir, TranscriptDir: s.TranscriptDir,
				Message: message, Prompt: prompt,
				EvidenceStart: &evidenceStart, Tools: r.tools(s), Inbox: r.turnInbox(s, q),
				PreserveObjective: preserve,
				CanWait:           func() bool { return r.hasActiveChild(s) },
				OnHandoff:         func(detail string) { q.handoff = detail },
				OnTool:            recordTool,
				Emit:              emit,
			}
		}
		result, err, retryExhausted = r.runAttempts(ctx, s, cfg, q.preview, func(ctx context.Context, retry int) (string, error) {
			q.handoff = ""
			return r.runTurn(ctx, cfg, makeTurn(retry), s, q.key, q.profile)
		})
	}
	if err := r.finishTools(q.preview); err != nil {
		r.mainEvent("storage_error", s, "未完成的工具状态保存失败")
	}
	status := "completed"
	if err != nil {
		status = "failed"
		result = err.Error()
		var incomplete *agent.ResearchIncompleteError
		if errors.As(err, &incomplete) && !retryExhausted {
			status = incomplete.Status
			if status == "waiting" {
				result = incomplete.Detail
			}
		} else if errors.Is(err, agent.ErrIncompleteRun) && !retryExhausted {
			status = "interrupted"
		}
	}
	r.mu.Lock()
	defer func() {
		r.active[s.ID].cancel(nil)
		delete(r.active, s.ID)
		r.mu.Unlock()
		pulse(r.wake)
	}()
	if ctx.Err() != nil {
		status = "cancelled"
		result = "本轮已停止。"
		if r.ctx.Err() != nil {
			status = "interrupted"
			result = "项目已关闭，本轮中断。未重放原请求。"
		} else if errors.Is(context.Cause(ctx), agent.AbortPausedByUser) {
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
	if err := r.routeOutcome(s, q, &end); err != nil {
		r.mainEvent("dispatch_error", s, err.Error())
	}
	if err := r.P.FinishTurn(s, q.id, end); err != nil {
		r.mainEvent("storage_error", s, err.Error())
	}
}
