package toolmcp

import (
	"context"
	"os"
	"os/exec"

	"github.com/Hylfrd/Crashaholic/internal/secureenv"
)

// stdioCommand runs a configured local MCP server as the current user while
// stripping unrelated credentials from the inherited environment.
func stdioCommand(ctx context.Context, workDir, executable string, args ...string) (*exec.Cmd, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = workDir
	cmd.Env = secureenv.Sanitize(os.Environ())
	return cmd, nil
}
