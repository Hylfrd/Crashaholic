package manual

import (
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
)

func progressCompleted(progress project.FlagProgress) bool {
	return progress.IsCompleted || progress.FlagCount > 0 && progress.CorrectFlagCount >= progress.FlagCount
}

func (r *Runtime) DefaultWriteups() bool { return true }

func (r *Runtime) PrepareOpen(core *runtime.Engine, managed bool) error {
	if !managed {
		return nil
	}
	_, err := core.P.DB.Exec("UPDATE options SET paused=1,manual_start=0")
	return err
}

func (r *Runtime) RunOpen(_ *runtime.Engine, options runtime.Options) bool {
	return !options.Paused
}

func (r *Runtime) Completed(_ *runtime.Engine, progress *project.FlagProgress, _ int) bool {
	return progress != nil && progressCompleted(*progress)
}

func (r *Runtime) WaitingStatus(_ *runtime.Engine, flags []project.Flag) string {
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
