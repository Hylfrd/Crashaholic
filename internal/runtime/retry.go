package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

const maxRunRetries = 5

// shouldRetryRun retries every execution failure uniformly, without matching
// provider-specific error codes or message text. Cancellation and explicit
// task outcomes are terminal states, not failures to replay.
func shouldRetryRun(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	// A provider's explicit policy refusal is an outcome, not a transient
	// transport failure. All other failures continue through this existing
	// five-attempt runtime retry path unchanged.
	if helperPolicyError(err) {
		return false
	}
	var incomplete *agent.TurnIncompleteError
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

func (r *Engine) runAttempts(
	ctx context.Context,
	s project.Session,
	preview *livePreview,
	resolve func() (agent.Config, string, error),
	run func(context.Context, agent.Config, string, int) (string, error),
) (string, error, bool) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err, false
		}
		cfg, profile, err := resolve()
		if err != nil {
			return "", err, false
		}
		observer := r.tokenObserver(s, cfg, preview.id)
		record := observer.Finished
		var recovered, modelFailed, switched atomic.Bool
		observer.Finished = func(result agent.ModelRequestResult) {
			if result.Status == "completed" {
				recovered.Store(true)
			}
			modelFailed.Store(result.Status != "completed")
			change, routeErr := r.recordModelResult(s, profile, result)
			if routeErr != nil {
				r.mainEvent("model_route_error", s, "模型路由状态保存失败")
			}
			if change {
				switched.Store(true)
			}
			record(result)
		}
		attemptCtx := agent.WithModelObserver(ctx, observer)
		recovered.Store(false)
		modelFailed.Store(false)
		switched.Store(false)
		result, err := run(attemptCtx, cfg, profile, attempt)
		if ctx.Err() != nil || !shouldRetryRun(err) {
			return result, err, false
		}
		// A new failed request after a valid response starts a new streak.
		// A successful model call followed by a local error still consumes a retry.
		if recovered.Load() && modelFailed.Load() {
			attempt = 0
		}
		// A working failover gets a fresh retry budget for the new route. This
		// lets that backup also prove five consecutive failures before the
		// next model is considered.
		if switched.Load() {
			attempt = 0
		}
		if attempt == maxRunRetries {
			return "", fmt.Errorf("已自动重试 %d 次仍失败：%w", maxRunRetries, err), true
		}
		r.mainEvent("turn_retry", s, marshal(map[string]any{
			"turn_id": preview.id, "attempt": attempt + 1, "max_retries": maxRunRetries,
			"profile": profile, "reason": err.Error(),
		}))
		preview.observe("turn_retry", "")
		if err = r.sleepRetry(ctx, retryDelay(attempt+1)); err != nil {
			return "", err, false
		}
	}
}

func (r *Engine) sleepRetry(ctx context.Context, delay time.Duration) error {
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
