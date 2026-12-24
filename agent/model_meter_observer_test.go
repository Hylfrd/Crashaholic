package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

type observerCompleteProvider struct {
	llm.Provider
	usage llm.Usage
	stop  string
	err   error
}

func (p *observerCompleteProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, p.stop, p.usage, p.err
}

func TestModelObserverFinishesEveryLogicalRequest(t *testing.T) {
	var started int
	var usage []llm.Usage
	var finished []ModelRequestResult
	observer := &ModelObserver{
		Started:  func() { started++ },
		Usage:    func(u llm.Usage) { usage = append(usage, u) },
		Finished: func(r ModelRequestResult) { finished = append(finished, r) },
	}
	ctx := WithModelObserver(t.Context(), observer)

	complete := meterProvider(ctx, &observerCompleteProvider{
		usage: llm.Usage{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 80, CacheWriteTokens: 4},
		stop:  "end_turn",
	}, nil)
	if _, _, _, err := complete.Complete(ctx, llm.CompletionRequest{}); err != nil {
		t.Fatal(err)
	}
	if started != 1 || len(finished) != 1 || finished[0].Status != "completed" ||
		finished[0].Usage.InputTokens != 100 || finished[0].Usage.OutputTokens != 20 ||
		finished[0].Usage.CacheReadTokens != 80 || finished[0].Usage.CacheWriteTokens != 4 ||
		finished[0].Duration < 0 {
		t.Fatalf("started=%d finished=%+v", started, finished)
	}

	stream := meterProvider(ctx, &scriptedStreamProvider{events: []llm.StreamEvent{
		{Type: llm.SEMessageStart},
		{Type: llm.SEMessageDelta, Usage: llm.Usage{InputTokens: 50, OutputTokens: 5, CacheReadTokens: 30}},
		{Type: llm.SEMessageDelta, Usage: llm.Usage{InputTokens: 80, OutputTokens: 12, CacheReadTokens: 55}},
		{Type: llm.SEMessageDelta, StopReason: "end_turn"},
		{Type: llm.SEMessageStop},
	}}, nil)
	for _, err := range streamEvents(t.Context(), stream) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if started != 2 || len(finished) != 2 || finished[1].Status != "completed" {
		t.Fatalf("stream finished=%+v", finished)
	}
	if got := finished[1].Usage; got.InputTokens != 80 || got.OutputTokens != 12 || got.CacheReadTokens != 55 {
		t.Fatalf("cumulative request usage=%+v", got)
	}
	var emitted llm.Usage
	for _, u := range usage[len(usage)-2:] {
		emitted.Add(u)
	}
	if emitted.InputTokens != 80 || emitted.OutputTokens != 12 || emitted.CacheReadTokens != 55 {
		t.Fatalf("emitted deltas sum=%+v", emitted)
	}

	interrupted := meterProvider(ctx, &scriptedStreamProvider{events: []llm.StreamEvent{{Type: llm.SEMessageStart}}}, nil)
	for _, err := range streamEvents(t.Context(), interrupted) {
		if !errors.Is(err, ErrIncompleteRun) {
			t.Fatalf("interrupted error=%v", err)
		}
	}
	if len(finished) != 3 || finished[2].Status != "interrupted" {
		t.Fatalf("interrupted finished=%+v", finished)
	}

	failed := meterProvider(ctx, &scriptedStreamProvider{err: errors.New("provider failed")}, nil)
	for range streamEvents(t.Context(), failed) {
	}
	if len(finished) != 4 || finished[3].Status != "failed" {
		t.Fatalf("failed finished=%+v", finished)
	}
}

func streamEvents(ctx context.Context, p llm.Provider) []error {
	var out []error
	for _, err := range p.Stream(ctx, llm.CompletionRequest{}) {
		if err != nil {
			out = append(out, err)
		}
	}
	return out
}
