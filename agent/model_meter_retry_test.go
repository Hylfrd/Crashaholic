package agent

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

type scriptedStreamProvider struct {
	llm.Provider
	events []llm.StreamEvent
	err    error
}

func (p *scriptedStreamProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		for _, event := range p.events {
			if !yield(event, nil) {
				return
			}
		}
		if p.err != nil {
			yield(llm.StreamEvent{}, p.err)
		}
	}
}

func TestInterruptedStreamNeverExposesToolUse(t *testing.T) {
	source := &scriptedStreamProvider{
		events: []llm.StreamEvent{
			{Type: llm.SETextDelta, Text: "working"},
			{Type: llm.SEToolUseStart, ToolID: "call-1", ToolName: "side_effect"},
			{Type: llm.SEToolInputJSON, Text: `{"path":"x"}`},
		},
		err: ErrIncompleteRun,
	}
	provider := meterProvider(t.Context(), source, nil)
	tools := 0
	var got error
	for event, err := range provider.Stream(t.Context(), llm.CompletionRequest{}) {
		if err != nil {
			got = err
			continue
		}
		if event.Type == llm.SEToolUseStart || event.Type == llm.SEToolInputJSON {
			tools++
		}
	}
	if !errors.Is(got, ErrIncompleteRun) || tools != 0 {
		t.Fatalf("error=%v tool events=%d; truncated stream must not start tools", got, tools)
	}
}

func TestCompleteStreamReleasesToolUseBeforeFinish(t *testing.T) {
	source := &scriptedStreamProvider{events: []llm.StreamEvent{
		{Type: llm.SEMessageStart},
		{Type: llm.SEToolUseStart, ToolID: "call-1", ToolName: "side_effect"},
		{Type: llm.SEToolInputJSON, Text: `{"path":"x"}`},
		{Type: llm.SEMessageDelta, StopReason: "tool_use"},
		{Type: llm.SEMessageStop},
	}}
	provider := meterProvider(t.Context(), source, nil)
	sequence := []llm.StreamEventType{}
	for event, err := range provider.Stream(t.Context(), llm.CompletionRequest{}) {
		if err != nil {
			t.Fatal(err)
		}
		sequence = append(sequence, event.Type)
	}
	if len(sequence) != 5 || sequence[1] != llm.SEToolUseStart || sequence[2] != llm.SEToolInputJSON || sequence[4] != llm.SEMessageStop {
		t.Fatalf("unexpected release order: %v", sequence)
	}
}
