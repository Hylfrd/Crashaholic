package agent

import (
	"context"
	"strings"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/compaction"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/google/uuid"
)

// One event per pass that actually rewrote history or requested a summary.
// Requests may exceed one if the SDK retried a summary within this pass.
type CompactionMetrics struct {
	ID, Trigger                                     string
	Started                                         time.Time
	LastTokens, Replaced, RemovedBytes, MarkerBytes int
	Requests, MessagesSummarized, PreTokens         int
	Applied                                         bool
	SummaryBytes                                    int
}
type compactionKey struct{}
type observedCompactor struct {
	harness.Compactor
	emit func(CompactionMetrics)
}

func observeCompaction(ctx context.Context, o *agentcore.Options) {
	obs, _ := ctx.Value(modelObserverKey{}).(*ModelObserver)
	if obs == nil || obs.Compacted == nil {
		return
	}
	if o.Compactor == nil && o.Compaction != nil {
		// Same construction as agentcore.NewSession for roles without
		// project-side tool compaction.
		o.Compactor = compaction.New(*o.Compaction, compaction.ProviderSummarizer(o.Provider, o.MaxTokens, o.NonStreaming))
		o.Compaction = nil
	}
	if o.Compactor != nil {
		o.Compactor = &observedCompactor{Compactor: o.Compactor, emit: obs.Compacted}
	}
}
func (e *CompactionMetrics) recordReduction(before, after []llm.Message) {
	for i := llm.LastBoundaryIndex(before) + 1; i < len(before); i++ {
		for j, old := range before[i].Content {
			if old.Type != llm.BlockToolResult || len(old.Content) == 0 {
				continue
			}
			a, b := old.Content[0].Text, after[i].Content[j].Content[0].Text
			if a != b {
				e.Replaced++
				e.RemovedBytes += len(a)
				e.MarkerBytes += len(b)
			}
		}
	}
}

func (o *observedCompactor) Pre(ctx context.Context, msgs []llm.Message, last int) []llm.Message {
	e := CompactionMetrics{ID: uuid.NewString(), Started: time.Now(), Trigger: "auto", LastTokens: last}
	out := o.Compactor.Pre(context.WithValue(ctx, compactionKey{}, &e), msgs, last)
	o.finish(e, msgs, out)
	return out
}

func (o *observedCompactor) Reactive(ctx context.Context, msgs []llm.Message) ([]llm.Message, bool) {
	e := CompactionMetrics{ID: uuid.NewString(), Started: time.Now(), Trigger: "reactive"}
	out, ok := o.Compactor.Reactive(context.WithValue(ctx, compactionKey{}, &e), msgs)
	if !ok {
		o.finish(e, msgs, msgs)
	} else {
		o.finish(e, msgs, out)
	}
	return out, ok
}
func (o *observedCompactor) finish(e CompactionMetrics, before, after []llm.Message) {
	if e.Requests == 0 && e.Replaced == 0 {
		return
	}
	if i := llm.LastBoundaryIndex(after); i > llm.LastBoundaryIndex(before) {
		if meta, ok := llm.ParseBoundaryMeta(after[i]); ok {
			e.Applied = true
			e.PreTokens = meta.PreTokens
			e.MessagesSummarized = meta.MessagesSummarized
			if i+1 < len(after) {
				body := strings.TrimPrefix(after[i+1].Text(), summaryLead)
				body = strings.TrimPrefix(strings.TrimSpace(body), "Summary:")
				e.SummaryBytes = len(strings.TrimSpace(body))
			}
		}
	}
	o.emit(e)
}
