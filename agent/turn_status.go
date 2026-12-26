package agent

import "strings"

// TurnIncompleteError reports an explicit, non-successful turn outcome. The
// runtime preserves its status instead of treating it as a transient failure
// that can be replayed. Cause keeps the underlying error for retry decisions.
type TurnIncompleteError struct {
	Status string
	Detail string
	Cause  error
}

func (e *TurnIncompleteError) Error() string {
	text := "本轮未完成（" + e.Status + "）：" + e.Detail
	if e.Cause != nil && !strings.Contains(text, e.Cause.Error()) {
		text += "：" + e.Cause.Error()
	}
	return text
}

func (e *TurnIncompleteError) Unwrap() error { return e.Cause }
