package agent

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
)

// activity carries one session event to the project progress callback.
type activity struct {
	Kind, Tool, Detail  string
	CallID              string
	Instruction, Result string
	Interrupted         bool
	IsError             bool
	Usage               *llm.Usage
}

const maxToolDetailBytes = 128 << 10

func boundedToolDetail(s string) string {
	if s == "" {
		return ""
	}
	original := len(s)
	if len(s) > maxToolDetailBytes {
		n := maxToolDetailBytes
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n] + "\n…（已截断，原始 " + strconv.Itoa(original) + " 字节）"
	}
	return s
}

var ErrIncompleteRun = errors.New("执行流缺少有效终止事件，已保留收到的内容与用量")

func captureRunSession(ctx context.Context, s *agentcore.Session, input string, emit func(activity)) (string, harness.TerminalReason, error) {
	var reason harness.TerminalReason
	rec := func(r activity) {
		if emit != nil {
			emit(r)
		}
	}
	toolNames := map[string]string{} // tool_use id -> name, to label results

	var tbuf strings.Builder
	var tkind string
	flush := func() {
		if tbuf.Len() == 0 {
			return
		}
		s := strings.TrimSpace(tbuf.String())
		k := tkind
		tbuf.Reset()
		tkind = ""
		if s != "" {
			rec(activity{Kind: k, Detail: s})
		}
	}
	addDelta := func(kind, text string) {
		if text == "" {
			return
		}
		if tkind != "" && tkind != kind {
			flush()
		}
		tkind = kind
		tbuf.WriteString(text)
	}
	lastTool := &runTrace{startedAt: time.Now()}
	var lastUsage *llm.Usage

	var finalText string
	var rerr error
	terminalSeen := false
	for ev, err := range s.Prompt(ctx, input) {
		if err != nil {
			flush()
			if ctx.Err() != nil { // engine/user cancellation, not a provider failure
				reason = harness.ReasonAbortedStreaming
				_, detail := terminalText(ctx, &harness.Terminal{Reason: reason, Err: ctx.Err()}, lastTool)
				rec(activity{Kind: "result", Detail: detail, Usage: lastUsage})
				return finalText, reason, ctx.Err()
			}
			reason = harness.ReasonModelError
			if errors.Is(err, ErrIncompleteRun) {
				reason = "incomplete_stream"
			}
			rec(activity{Kind: "result", IsError: true, Detail: err.Error(), Usage: lastUsage})
			return finalText, reason, err
		}
		switch ev.Kind {
		case harness.KindToolUse:
			if ev.ToolUse == nil {
				continue
			}
			flush()
			rawInstruction := boundedToolDetail(string(ev.ToolUse.Input))
			name, _ := researchTarget(ev.ToolUse.Name, ev.ToolUse.Input)
			toolNames[ev.ToolUse.ID] = name
			lastTool.start(ev.ToolUse.ID, name)
			rec(activity{Kind: "tool_use", CallID: ev.ToolUse.ID, Tool: name, Instruction: rawInstruction})
		case harness.KindToolResult:
			if ev.ToolResult == nil {
				continue
			}
			flush()
			lastTool.done(ev.ToolResult.ToolUseID)
			a := activity{Kind: "tool_result", CallID: ev.ToolResult.ToolUseID, Tool: toolNames[ev.ToolResult.ToolUseID], IsError: ev.ToolResult.IsError}
			var resultText strings.Builder
			for _, block := range ev.ToolResult.Content {
				if block.Type == llm.BlockText {
					if resultText.Len() > 0 {
						resultText.WriteByte('\n')
					}
					resultText.WriteString(block.Text)
					if a.IsError && (ctx.Err() != nil || block.Text == "tool execution interrupted") {
						a.Interrupted = true
					}
				}
			}
			a.Result = boundedToolDetail(resultText.String())
			rec(a)
			delete(toolNames, ev.ToolResult.ToolUseID)
		case harness.KindText:
			addDelta("text", ev.Text)
			rec(activity{Kind: "visible_delta", Detail: ev.Text})
		case harness.KindThinking:
			addDelta("thinking", ev.Text)
		case harness.KindUsage:
			// live cumulative token usage (per model turn). Emitted as a non-rendered
			// "usage" activity carrying only the token fields; the UI uses the latest
			// one for a running session's live token count. Don't flush() here — the
			// buffered final-answer text must stay for the KindResult de-dup.
			if ev.Usage != nil {
				u := *ev.Usage
				lastUsage = &u
				rec(activity{Kind: "usage", Usage: &u})
			}
		case harness.KindResult:
			if ev.Terminal != nil {
				terminalSeen = true
				finalText = ev.Terminal.Text
				reason = ev.Terminal.Reason
				if errors.Is(ev.Terminal.Err, ErrIncompleteRun) {
					reason = "incomplete_stream"
				}
				// the buffered tail text usually equals Terminal.Text (final answer);
				// drop it to avoid a duplicate record, the result row carries it.
				if tkind == "text" && strings.TrimSpace(tbuf.String()) == strings.TrimSpace(ev.Terminal.Text) {
					tbuf.Reset()
					tkind = ""
				}
				flush() // flush any trailing thinking / non-final text
				detail := ev.Terminal.Text
				if detail == "" || ev.Terminal.Reason == harness.ReasonAbortedTools || ev.Terminal.Reason == harness.ReasonAbortedStreaming {
					_, detail = terminalText(ctx, ev.Terminal, lastTool)
				}
				rec(activity{Kind: "result", IsError: ev.Terminal.Err != nil, Detail: detail, Usage: &ev.Terminal.Usage})
				if ev.Terminal.Err != nil {
					rerr = ev.Terminal.Err
				}
			}
		}
	}
	flush() // safety: any unflushed text if the stream ended without KindResult
	if !terminalSeen {
		rerr = ErrIncompleteRun
		reason = "incomplete_stream"
		if ctx.Err() != nil {
			rerr = ctx.Err()
			reason = harness.ReasonAbortedStreaming
		}
		rec(activity{Kind: "result", IsError: true, Detail: rerr.Error(), Usage: lastUsage})
	}
	return finalText, reason, rerr
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if before, _, found := strings.Cut(s, "\n"); found {
		s = before
	}
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max]) + "…"
	}
	return s
}
