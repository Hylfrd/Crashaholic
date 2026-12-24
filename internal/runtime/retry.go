package runtime

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
)

const maxRunRetries = 5

// shouldRetryRun retries every execution failure uniformly, without matching
// provider-specific error codes or message text. Cancellation and explicit
// research outcomes are terminal states, not failures to replay.
func shouldRetryRun(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var incomplete *agent.ResearchIncompleteError
	if errors.As(err, &incomplete) {
		switch incomplete.Status {
		case "waiting", "blocked", "stalled", "timed_out", "cancelled", "paused", "budget_exhausted":
			return false
		}
	}
	return true
}

func retryDelay(attempt int) time.Duration {
	seconds := [...]time.Duration{2, 4, 8, 16, 30}
	return seconds[attempt-1]*time.Second + time.Duration(time.Now().UnixNano()%int64(500*time.Millisecond))
}

func (r *Runtime) runAttempts(ctx context.Context, s project.Session, preview *livePreview, run func(int) (string, error)) (string, error, bool) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err, false
		}
		result, err := run(attempt)
		if ctx.Err() != nil || !shouldRetryRun(err) {
			return result, err, false
		}
		if attempt == maxRunRetries {
			return "", fmt.Errorf("已自动重试 %d 次仍失败：%w", maxRunRetries, err), true
		}
		r.mainEvent("turn_retry", s, marshal(map[string]any{"turn_id": preview.id, "attempt": attempt + 1, "max_retries": maxRunRetries, "reason": err.Error()}))
		preview.observe("turn_retry", "")
		if err = r.sleepRetry(ctx, retryDelay(attempt+1)); err != nil {
			return "", err, false
		}
	}
}

func (r *Runtime) sleepRetry(ctx context.Context, delay time.Duration) error {
	if r.retrySleep != nil {
		return r.retrySleep(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
