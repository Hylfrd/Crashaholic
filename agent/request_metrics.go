package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/Autumn-27/norma/compaction"
	"github.com/Autumn-27/norma/llm"
)

// ContextBlock describes a logical piece of the provider input. Content hashes
// deliberately ignore call IDs (duplicate payloads); Ref distinguishes their
// positions in the protocol. Neither contains message text or arguments.
type ContextBlock struct {
	Kind, Digest, Ref string
	Bytes             int
}

type RequestMetrics struct {
	Started                                        time.Time
	AttemptID, SummaryID, StopReason               string
	Stream                                         bool
	MaxTokens, Messages, Tools                     int
	MessageEstimateTokens                          int
	FirstDeltaMS                                   *int64
	TextBytes, ThinkingBytes, ArgumentBytes, Calls int
	Blocks                                         []ContextBlock
	Wire                                           WireUsage
}

type metricsKey struct{}

func (p *modelMeterProvider) measure(ctx context.Context, r llm.CompletionRequest, start time.Time, stream bool) (context.Context, *RequestMetrics) {
	if p.observer.Finished == nil {
		return ctx, nil
	}
	m := &RequestMetrics{Started: start, AttemptID: p.attemptID, Stream: stream, MaxTokens: r.MaxTokens, Messages: len(r.Messages), Tools: len(r.Tools)}
	if event, ok := ctx.Value(compactionKey{}).(*CompactionMetrics); ok {
		m.SummaryID = event.ID
		event.Requests++
	}
	m.Blocks = measureInput(r)
	// Same local approximation used by Norma without provider counters.
	// It covers messages only, not system prompts or tool schemas.
	m.MessageEstimateTokens = compaction.EstimateTokens(r.Messages) * 4 / 3
	return context.WithValue(ctx, metricsKey{}, m), m
}

func fingerprint(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

const summaryLead = "This session is being continued from a previous conversation that ran out of context. The conversation is summarized below:\n\n"

func measureInput(r llm.CompletionRequest) []ContextBlock {
	// Hash the provider-neutral projection, not HTTP headers, credentials,
	// raw bodies or model-specific serialized token IDs.
	out := make([]ContextBlock, 0, 2+len(r.Messages)*2)
	add := func(kind, ref string, data []byte) {
		b := ContextBlock{Kind: kind, Bytes: len(data), Digest: fingerprint(data)}
		if ref != "" {
			b.Ref = fingerprint([]byte(ref))
		}
		out = append(out, b)
	}
	system, _ := json.Marshal(r.System)
	tools, _ := json.Marshal(r.Tools)
	add("system", "", system)
	add("tools", "", tools)
	for _, msg := range r.Messages {
		for i, b := range msg.Content {
			// Include the message boundary and role in the reference.
			ref := string(msg.Role)
			if i == 0 {
				ref += ":first"
			}
			switch b.Type {
			case llm.BlockThinking:
				add("thinking", ref+b.Signature, []byte(b.Thinking))
			case llm.BlockToolUse:
				add("tool_call", ref+b.ID, append([]byte(b.Name+"\x00"), b.Input...))
			case llm.BlockToolResult:
				k := "tool_result"
				if b.IsError {
					ref += ":error"
				}
				for j, part := range b.Content {
					kind := k
					if j == 0 && strings.HasPrefix(part.Text, "["+recallResult+" ref=") {
						kind = "recall_marker"
					}
					add(kind, ref+b.ToolUseID, []byte(part.Text))
				}
			case llm.BlockText:
				k := "message"
				switch {
				case msg.Role == llm.RoleAssistant:
					k = "reply"
				case strings.HasPrefix(b.Text, summaryLead):
					k = "summary"
				case strings.HasPrefix(b.Text, "[内部消息 #"):
					k = "internal"
				case strings.HasPrefix(b.Text, "[宿主重试]"):
					k = "retry"
				case strings.HasPrefix(b.Text, "[用户追加消息 #"):
					k = "live"
				}
				add(k, ref, []byte(b.Text))
			}
		}
	}
	return out
}

func (m *RequestMetrics) complete(msg llm.Message, stop string) {
	m.StopReason = stop
	for _, b := range msg.Content {
		switch b.Type {
		case llm.BlockText:
			m.TextBytes += len(b.Text)
		case llm.BlockThinking:
			m.ThinkingBytes += len(b.Thinking)
		case llm.BlockToolUse:
			m.Calls++
			m.ArgumentBytes += len(b.Input)
		}
	}
}

func (m *RequestMetrics) observe(e llm.StreamEvent) {
	if m == nil {
		return
	}
	if e.StopReason != "" {
		m.StopReason = e.StopReason
	}
	switch e.Type {
	case llm.SETextDelta:
		m.TextBytes += len(e.Text)
	case llm.SEThinkingDelta:
		m.ThinkingBytes += len(e.Text)
	case llm.SEToolInputJSON:
		m.ArgumentBytes += len(e.Text)
	case llm.SEToolUseStart:
		m.Calls++
	default:
		return
	}
	if m.FirstDeltaMS == nil && (e.Text != "" || e.Type == llm.SEToolUseStart) {
		ms := time.Since(m.Started).Milliseconds()
		m.FirstDeltaMS = &ms
	}
}
