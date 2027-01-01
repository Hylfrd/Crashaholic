package agent

import (
	"context"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
)

// CheckModelHealth performs one lightweight completion without a transcript or
// project tools. It is used only to decide whether a higher-priority route can
// be restored; probe failures never contribute to Session failure counters.
func CheckModelHealth(ctx context.Context, cfg Config) error {
	provider, err := cfg.NewProvider()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, stop, _, err := provider.Complete(ctx, llm.CompletionRequest{
		System:    []string{"This is a service health check. Reply briefly."},
		Messages:  []llm.Message{llm.UserText("Reply OK.")},
		MaxTokens: 128,
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(stop) == "" {
		return ErrIncompleteRun
	}
	return nil
}
