package agent

import (
	"context"
	"errors"
)

// AbortCause names why an agent run's context was cancelled. Every cancellation
// site should attach one so the activity trace can report the real initiator.
type AbortCause struct {
	Code  string
	Short string
	Text  string
}

func (c *AbortCause) Error() string { return c.Text }

func cause(code, short, text string) *AbortCause {
	return &AbortCause{Code: code, Short: short, Text: text}
}

var (
	AbortPausedByUser      = cause("paused_by_user", "用户暂停了项目", "项目已暂停，当前题目会话停止执行，历史和已保存的文件保留。")
	AbortChatStoppedByUser = cause("chat_stopped_by_user", "用户停止了本轮对话", "用户停止了当前会话，可以在保留历史的情况下继续发送消息。")
	AbortShutdown          = cause("shutdown", "项目已关闭", "项目已关闭，正在执行的轮次标记为中断，重开时不会自动重放。")
	AbortRunHardTimeout    = cause("run_hard_timeout", "会话超时", "本轮运行超过了角色设置中的时间上限。")
)

// AbortReason resolves the named cause attached to a cancelled run context.
func AbortReason(ctx context.Context) (code, short, text string, ok bool) {
	c := context.Cause(ctx)
	if c == nil {
		return "", "", "", false
	}
	var ac *AbortCause
	if errors.As(c, &ac) {
		return ac.Code, ac.Short, ac.Text, true
	}
	switch {
	case errors.Is(c, context.DeadlineExceeded):
		return "deadline_exceeded", "运行超时",
			"当前运行已超过截止时间。", true
	case errors.Is(c, context.Canceled):
		return "canceled_no_cause", "运行已取消",
			"本轮运行已停止，没有额外的取消原因。", true
	default:
		return "other", firstLine(c.Error(), 80), c.Error(), true
	}
}
