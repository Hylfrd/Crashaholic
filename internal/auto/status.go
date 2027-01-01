package auto

import "github.com/Hylfrd/Crashaholic/internal/runtime"

// Status adds automatic-discovery skeletons to the shared project view.
// Manual projects never expose these pending auto candidates.
func (r *Runtime) Status() (map[string]any, error) {
	return r.Engine.Status()
}

func (r *Runtime) AdditionalChallenges(core *runtime.Engine) ([]map[string]any, error) {
	return core.PendingChallenges()
}
