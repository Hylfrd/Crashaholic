package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/compaction"
	"github.com/Autumn-27/norma/llm"
)

func TestObservedCompactionTracksActualBoundary(t *testing.T) {
	for _, stream := range []bool{true, false} {
		var got ModelRequestResult
		var events []CompactionMetrics
		observer := &ModelObserver{Finished: func(r ModelRequestResult) { got = r }, Compacted: func(e CompactionMetrics) { events = append(events, e) }}
		ctx := WithModelObserver(context.Background(), observer)
		var p llm.Provider = &observerCompleteProvider{stop: "max_tokens"}
		if stream {
			p = &scriptedStreamProvider{events: []llm.StreamEvent{
				{Type: llm.SETextDelta, Text: "<summary>short</summary>"},
				{Type: llm.SEMessageDelta, StopReason: "end_turn"},
			}}
		}
		opts := agentcore.Options{Provider: meterProvider(ctx, p, nil), NonStreaming: !stream, Compaction: &compaction.Config{ContextWindow: 256000}}
		observeCompaction(ctx, &opts)
		msgs := make([]llm.Message, 15)
		for i := range msgs {
			msgs[i] = llm.UserText("example")
		}
		out := opts.Compactor.Pre(ctx, msgs, 235000)
		if llm.LastBoundaryIndex(out) < 0 || len(events) != 1 || got.Details == nil {
			t.Fatal("missing summary")
		}
		e := events[0]
		if !e.Applied || e.PreTokens != 235000 || e.Requests != 1 || e.MessagesSummarized != 7 || e.ID != got.Details.SummaryID {
			t.Fatalf("boundary mismatch: %+v", e)
		}
		if stream {
			if e.SummaryBytes != 5 || got.Details.TextBytes != len("<summary>short</summary>") {
				t.Fatal("raw versus formatted size")
			}
		} else if e.SummaryBytes != 0 || got.Details.StopReason != "max_tokens" {
			t.Fatal("empty summary not observable")
		}
	}
}
func TestUsageProbeHonorsZeroAndSplitFrames(t *testing.T) {
	var u WireUsage
	p := usageProbe{usage: &u, sse: true}
	for _, chunk := range []string{"data: " + strings.Repeat("x", 2<<20) + "\n", "data: {\"response\":{\"us", "age\":{\"input_tokens_details\":{\"cached_tokens\":0},\"output_tokens_details\":{\"reasoning_tokens\":32}}}}\n\n"} {
		p.read([]byte(chunk), false)
	}
	if u.Cached == nil || *u.Cached != 0 || u.Reasoning == nil || *u.Reasoning != 32 || u.Hit != nil {
		t.Fatalf("usage=%+v", u)
	}
}
