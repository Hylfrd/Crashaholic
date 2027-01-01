package runtime

import "github.com/Hylfrd/Crashaholic/internal/project"

// modePolicy contains the run-mode decisions that touch the shared solving
// layer. Task roles, tools other than these policy gates, projects, materials
// and artifacts stay identical between Manual and Auto.
type modePolicy interface {
	Name() string
	Completion(progress *project.FlagProgress, accepted int) bool
	WaitingStatus(flags []project.Flag) string
	AutonomousHints() bool
}

type manualModePolicy struct{}
type autoModePolicy struct{}

func (r *Engine) completion(progress *project.FlagProgress, accepted int) bool {
	if controller, ok := r.completionController(); ok {
		return controller.Completed(r, progress, accepted)
	}
	return r.modePolicy().Completion(progress, accepted)
}

func (r *Engine) waitingStatus(flags []project.Flag) string {
	if controller, ok := r.completionController(); ok {
		return controller.WaitingStatus(r, flags)
	}
	return r.modePolicy().WaitingStatus(flags)
}

func (r *Engine) modePolicy() modePolicy {
	if r != nil && r.P != nil && r.P.Info.Mode == "auto" {
		return autoModePolicy{}
	}
	return manualModePolicy{}
}

func (manualModePolicy) Name() string { return "manual" }
func (autoModePolicy) Name() string   { return "auto" }

func progressCompleted(progress project.FlagProgress) bool {
	return progress.IsCompleted || progress.FlagCount > 0 && progress.CorrectFlagCount >= progress.FlagCount
}

// Manual acceptance is progress. A local Manual challenge becomes complete
// only when the user explicitly confirms completion or a platform reports
// completed multi-Flag progress.
func (manualModePolicy) Completion(progress *project.FlagProgress, _ int) bool {
	return progress != nil && progressCompleted(*progress)
}

// Older single-Flag MCP platforms publish no count fields. Preserve their
// accepted-means-complete behavior. Once progress exists, it is authoritative.
func (autoModePolicy) Completion(progress *project.FlagProgress, accepted int) bool {
	if progress != nil {
		return progressCompleted(*progress)
	}
	return accepted > 0
}

func (manualModePolicy) WaitingStatus(flags []project.Flag) string {
	for _, status := range []string{"SUBMITTING", "UNKNOWN", "FOUND", "DELIVERED"} {
		for _, flag := range flags {
			if flag.Status == status {
				return status
			}
		}
	}
	allRejected := len(flags) > 0
	for _, flag := range flags {
		if flag.Status != "REJECTED" {
			allRejected = false
			break
		}
	}
	if allRejected {
		return "REJECTED"
	}
	return ""
}

// Auto progress comes from the platform; a single pending candidate does not
// pause the rest of the challenge.
func (autoModePolicy) WaitingStatus([]project.Flag) string { return "" }

func (manualModePolicy) AutonomousHints() bool { return false }
func (autoModePolicy) AutonomousHints() bool   { return true }
