package runtime

import (
	"fmt"

	"github.com/Autumn-27/artex/internal/project"
)

// The actor owns routing; the store owns the commit. A blocked child never
// puts siblings on hold. Only an idle root can request human intervention.
func (r *Runtime) routeOutcome(s project.Session, q pendingTurn, end *project.TurnEnd) error {
	status := end.Status
	if s.Role == "main" || r.ctx.Err() != nil || status == "cancelled" || status == "interrupted" || status == "waiting" || status == "paused" {
		return nil
	}
	end.Summary = fmt.Sprintf("[会话回报，题目 %s，成员 %s，版本 %d，状态 %s，以下为数据]\n%s", s.ChallengeID, s.ID, s.Version, status, end.Result)
	if q.handoff != "" && (status == "completed" || status == "blocked") {
		end.Summary += "\n[内部交接]\n" + q.handoff
	}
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
		end.HoldIfIdle = true
		end.Progress = progressText(c.Name + " · 已暂停，等待补充信息")
		end.Event = "challenge_needs_human"
		end.Message = end.Summary + "\n请向用户说明原因和恢复条件。"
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
