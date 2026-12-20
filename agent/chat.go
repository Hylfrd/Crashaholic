package agent

import (
	"context"
	"fmt"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/agentcore"
)

// A turn owns its SDK session. The next turn resumes the same transcript.
func runSession(ctx context.Context, opts agentcore.Options, agentKey, message string, research *ctfResearchRun, emit func(db.Activity)) (string, error) {
	s := agentcore.NewSession(opts)
	defer s.Close()
	// An absent transcript starts a new conversation. Other errors stop the turn.
	if opts.Transcript != nil {
		if err := resumeSession(s, opts.SessionID); err != nil {
			return "", err
		}
	}
	if research != nil {
		return captureCTFResearch(ctx, s, research, message, agentKey, emit)
	}
	text, reason, err := captureRunSession(ctx, s, message, func(r db.Activity) {
		if emit != nil {
			r.Worker = agentKey
			emit(r)
		}
	})
	if observer, ok := ctx.Value(modelObserverKey{}).(*ModelObserver); ok && observer.Terminal != nil {
		observer.Terminal(reason)
	}
	if err == nil && reason != "completed" {
		err = fmt.Errorf("执行结束：%s", reason)
	}
	return text, err
}
