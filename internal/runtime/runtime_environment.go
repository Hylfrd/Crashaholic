package runtime

import (
	"context"
	"os/exec"

	"github.com/Hylfrd/Crashaholic/internal/environment"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/toolmcp"
)

// environmentRunner gives local stdio MCP servers the same platform,
// application, project, and session scratch boundary as Bash. No host PATH or
// supervisor environment is inherited.
func (r *Runtime) environmentRunner(s project.Session) toolmcp.CommandRunner {
	env := r.Config.Tools.Runtime
	if env == nil {
		return nil
	}
	return func(ctx context.Context, _ string, executable string, args ...string) (*exec.Cmd, error) {
		return env.Command(ctx, environment.Scope{
			ProjectDir: r.P.Dir,
			WorkDir:    s.WorkDir,
			SourceDir:  s.SourceDir,
			SharedDir:  s.SharedDir,
			SessionID:  s.ID,
		}, executable, args...)
	}
}

func (r *Runtime) clearSessionScratch(id string) {
	if r.Config.Tools.Runtime != nil {
		_ = r.Config.Tools.Runtime.RemoveSessionScratch(r.P.Dir, id)
	}
}

func (r *Runtime) clearProjectScratch() {
	if r.Config.Tools.Runtime != nil {
		_ = r.Config.Tools.Runtime.RemoveProjectScratch(r.P.Dir)
	}
}
