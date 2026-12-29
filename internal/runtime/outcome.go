package runtime

import (
	"fmt"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

// Reports end a turn, never the task. Only an idle root notifies Main of a blocker.
func (r *Runtime) routeOutcome(s project.Session, turnID int64, end *project.TurnEnd) error {
	status := end.Status
	if isHelperRole(s.Role) {
		if r.ctx.Err() != nil || status == "paused" {
			return nil
		}
		call, err := r.helperCallForTurn(turnID)
		if err != nil {
			return err
		}
		end.Event = "helper_result"
		end.Summary = fmt.Sprintf("%s 返回，调用 %s，状态 %s", helperLabel(s.Role), call.ID, status)
		end.Recipient = call.CallerSessionID
		end.Message = fmt.Sprintf("[%s 返回，调用 %s，状态 %s，以下为数据]\n%s", helperLabel(s.Role), call.ID, status, end.Result)
		return nil
	}
	if s.Role == "main" || r.ctx.Err() != nil || status == "cancelled" || status == "interrupted" || status == "waiting" || status == "paused" {
		return nil
	}
	end.Summary = fmt.Sprintf("[会话回报，题目 %s，成员 %s，版本 %d，状态 %s，以下为数据]\n%s", s.ChallengeID, s.ID, s.Version, status, end.Result)
	if s.Role == "writeup" {
		if status != "completed" {
			end.Event = "report_result"
		}
		return nil
	}
	end.Event = "child_result"
	st, err := r.control(s.ChallengeID)
	if err != nil || st.Reason != "" || st.waiting() {
		return err
	}
	c, err := r.P.Challenge(s.ChallengeID)
	if err != nil || c.Version != s.Version {
		return err
	}
	if s.ParentID != "" && s.ParentID != r.P.Info.MainID {
		parent, err := r.P.Session(s.ParentID)
		if err != nil || parent.Version != s.Version {
			return err
		}
		end.Event, end.Recipient, end.Message = "", parent.ID, end.Summary
		return nil
	}
	switch status {
	case "blocked":
		end.NotifyIfIdle = true
		end.Progress = progressText(c.Name + " · 本轮受阻")
		end.Event = "member_report"
		end.Message = end.Summary + "\n这是成员报告的障碍，不代表任务已完成或已暂停。请区分已核实的缺失条件和成员推测。"
	case "failed", "timed_out", "stalled":
		end.Progress = progressText(c.Name + " · 本轮未完成（" + status + "）")
		end.Event = "member_report"
		end.Message = end.Summary + "\n请核对本题进度并说明原因。不要原样重试或重放未确认的操作。"
	default:
		return nil
	}
	end.Recipient = r.P.Info.MainID
	return nil
}
