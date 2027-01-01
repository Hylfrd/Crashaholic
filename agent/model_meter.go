package agent

import (
	"context"
	"errors"
	"iter"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/google/uuid"
)

// ModelRequestResult describes one logical model request. Usage is the total
// returned by that request, not a delta from an earlier request.
type ModelRequestResult struct {
	Usage           llm.Usage
	Duration        time.Duration
	Status          string
	Details         *RequestMetrics
	UpstreamFailure bool
}

// ModelObserver belongs to one turn. Callbacks are optional. Started counts
// logical requests, including continuations and context summaries. Finished
// fires exactly once for every request that passed Started.
type ModelObserver struct {
	Started   func()
	Usage     func(llm.Usage)
	Finished  func(ModelRequestResult)
	Compacted func(CompactionMetrics)
	Terminal  func(harness.TerminalReason)
}
type modelObserverKey struct{}

func WithModelObserver(ctx context.Context, observer *ModelObserver) context.Context {
	return context.WithValue(ctx, modelObserverKey{}, observer)
}
func meterProvider(ctx context.Context, provider llm.Provider, mail *liveMail) llm.Provider {
	observer, _ := ctx.Value(modelObserverKey{}).(*ModelObserver)
	if observer == nil {
		observer = &ModelObserver{}
	}
	return &modelMeterProvider{Provider: provider, observer: observer, mail: mail, attemptID: uuid.NewString()}
}

type modelMeterProvider struct {
	llm.Provider
	observer  *ModelObserver
	mail      *liveMail
	attemptID string
}

func modelRequestStatus(err error) string {
	switch {
	case err == nil:
		return "completed"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrIncompleteRun):
		return "interrupted"
	default:
		return "failed"
	}
}

func (p *modelMeterProvider) Complete(ctx context.Context, r llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if err := ctx.Err(); err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	callerCtx := ctx
	started := time.Now()
	if p.observer.Started != nil {
		p.observer.Started()
	}
	ack := p.mail.prepare(ctx, &r)
	ctx, metrics := p.measure(ctx, r, started, false)
	m, stop, usage, err := p.Provider.Complete(ctx, r)
	if p.observer.Usage != nil {
		p.observer.Usage(usage)
	}
	if err == nil && stop == "" {
		err = ErrIncompleteRun
	}
	if p.observer.Finished != nil {
		metrics.complete(m, stop)
		p.observer.Finished(ModelRequestResult{
			Usage: usage, Duration: time.Since(started), Status: modelRequestStatus(err), Details: metrics,
			UpstreamFailure: err != nil && callerCtx.Err() == nil,
		})
	}
	if err == nil && ack != nil {
		ack()
	}
	return m, stop, usage, err
}
func usageDelta(previous *llm.Usage, current llm.Usage) llm.Usage {
	next := llm.Usage{InputTokens: max(previous.InputTokens, current.InputTokens), OutputTokens: max(previous.OutputTokens, current.OutputTokens), CacheReadTokens: max(previous.CacheReadTokens, current.CacheReadTokens), CacheWriteTokens: max(previous.CacheWriteTokens, current.CacheWriteTokens)}
	delta := llm.Usage{InputTokens: next.InputTokens - previous.InputTokens, OutputTokens: next.OutputTokens - previous.OutputTokens, CacheReadTokens: next.CacheReadTokens - previous.CacheReadTokens, CacheWriteTokens: next.CacheWriteTokens - previous.CacheWriteTokens}
	*previous = next
	return delta
}
func (p *modelMeterProvider) Stream(ctx context.Context, r llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if err := ctx.Err(); err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		callerCtx := ctx
		started := time.Now()
		if p.observer.Started != nil {
			p.observer.Started()
		}
		var received llm.Usage
		ack := p.mail.prepare(ctx, &r)
		callCtx, metrics := p.measure(ctx, r, started, true)
		finished := false
		finish := func(err error) {
			if finished {
				return
			}
			finished = true
			if p.observer.Finished != nil {
				p.observer.Finished(ModelRequestResult{
					Usage: received, Duration: time.Since(started), Status: modelRequestStatus(err), Details: metrics,
					UpstreamFailure: err != nil && callerCtx.Err() == nil,
				})
			}
		}
		terminal := false
		var toolEvents, terminalEvents []llm.StreamEvent
		for event, err := range p.Provider.Stream(callCtx, r) {
			metrics.observe(event)
			if delta := usageDelta(&received, event.Usage); p.observer.Usage != nil && delta != (llm.Usage{}) {
				p.observer.Usage(delta) // Persist before yielding, including interrupted streams.
			}
			if err != nil {
				// Tool_use blocks are withheld until the provider confirms a
				// complete response. Norma starts tools as soon as those blocks
				// arrive, so emitting them before a truncated stream would create
				// side effects the retry could not safely replay.
				finish(err)
				yield(llm.StreamEvent{}, err)
				return
			}
			if event.StopReason != "" {
				terminal = true
				terminalEvents = append(terminalEvents, event)
				continue
			}
			switch event.Type {
			case llm.SEToolUseStart, llm.SEToolInputJSON:
				toolEvents = append(toolEvents, event)
				continue
			case llm.SEMessageStop:
				terminalEvents = append(terminalEvents, event)
				continue
			}
			if !yield(event, nil) {
				finish(context.Canceled)
				return
			}
		}
		if terminal {
			// The provider finished validly. Record that before handing the
			// buffered events downstream, even if a consumer stops early.
			finish(nil)
			for _, event := range toolEvents {
				if !yield(event, nil) {
					return
				}
			}
			for _, event := range terminalEvents {
				if !yield(event, nil) {
					return
				}
			}
			if ack != nil {
				ack()
			}
			return
		}
		// Some adapters synthesize message_stop at EOF. Require the provider's
		// actual finish reason so a truncated SSE body is never a completed turn.
		err := ErrIncompleteRun
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		finish(err)
		yield(llm.StreamEvent{}, err)
	}
}
