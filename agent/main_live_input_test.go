package agent

import (
	"context"
	"errors"
	"github.com/Autumn-27/norma/llm"
	"strings"
	"testing"
)

func TestMainUserTextRequiresSuccessfulResponse(t *testing.T) {
	ctx := t.Context()
	stream := &mailStream{}
	delivered := false
	inbox := newLiveMail(&TurnInbox{
		UserInput: true,
		Peek: func(context.Context, int64) []TurnMessage {
			if delivered {
				return nil
			}
			return []TurnMessage{{ID: 94, Text: "new request"}}
		},
		Delivered: func(id int64) {
			if delivered || id != 94 {
				t.Fatal("duplicate or incorrect receipt", id)
			}
			delivered = true
		},
	})
	provider := meterProvider(ctx, stream, inbox)
	req := llm.CompletionRequest{Tools: []llm.ToolSchema{{Name: "project_status"}}}
	attempt := func() error {
		for _, err := range provider.Stream(ctx, req) {
			if err != nil {
				return err
			}
		}
		return nil
	}
	if !errors.Is(attempt(), ErrIncompleteRun) || delivered {
		t.Fatal("truncated stream acknowledged user input")
	}
	stream.finish = true
	if err := attempt(); err != nil || !delivered || len(stream.request.Messages) != 1 || !strings.Contains(stream.request.Messages[0].Text(), "用户追加消息") {
		t.Fatal("missing or duplicated user retry", err)
	}
	if err := attempt(); err != nil || len(stream.request.Messages) != 0 {
		t.Fatal("replayed delivered prompt", err)
	}
}
