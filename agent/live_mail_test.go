package agent

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

type mailStream struct {
	llm.Provider
	finish  bool
	request llm.CompletionRequest
}

func (p *mailStream) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.request = req
	return func(yield func(llm.StreamEvent, error) bool) {
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "ok"}, nil) {
			return
		}
		if p.finish {
			yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn"}, nil)
		}
	}
}

func TestLiveMailStreamReceipt(t *testing.T) {
	ctx := t.Context()
	stream := &mailStream{}
	acked := 0
	in := newLiveMail(&TurnInbox{
		Peek: func(context.Context, int64) []TurnMessage { return []TurnMessage{{ID: 17, Text: "late note"}} },
		Delivered: func(id int64) {
			if id != 17 {
				t.Fatal(id)
			}
			acked++
		},
	})
	p := meterProvider(ctx, stream, in)
	req := llm.CompletionRequest{Messages: []llm.Message{llm.UserText("start")}}
	run := func() error {
		for _, err := range p.Stream(ctx, req) {
			if err != nil {
				return err
			}
		}
		return nil
	}
	stream.finish = true
	if run() != nil || len(stream.request.Messages) != 1 || acked != 0 {
		t.Fatal("summary consumed a peer message")
	}
	req.Tools = []llm.ToolSchema{{Name: "sample"}}
	stream.finish = false
	if !errors.Is(run(), ErrIncompleteRun) || acked != 0 {
		t.Fatal("truncated stream acknowledged mail")
	}
	stream.finish = true
	if run() != nil || acked != 1 || len(stream.request.Messages) != 2 || !strings.Contains(stream.request.Messages[1].Text(), "late note") {
		t.Fatal("retry did not deliver the note")
	}
}
