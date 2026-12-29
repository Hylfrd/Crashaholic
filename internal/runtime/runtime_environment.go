package runtime

import (
	"context"
	"os/exec"

	"github.com/Hylfrd/Crashaholic/internal/environment"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/toolmcp"
)

// environmentRunner gives local stdio MCP servers the same rootfs and project
// boundary as Bash. The MCP command and arguments are resolved inside the
// mounted rootfs; no host PATH or supervisor environment is inherited.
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
		}, executable, args...)
	}
}
