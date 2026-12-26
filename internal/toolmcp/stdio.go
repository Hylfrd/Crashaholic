package toolmcp

import (
	"context"
	"os"
	"os/exec"
)

// stdioCommand runs a configured local MCP server as the current user with the
// host filesystem and inherited environment, matching the normal shell runner.
func stdioCommand(ctx context.Context, workDir, executable string, args ...string) (*exec.Cmd, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = workDir
	cmd.Env = os.Environ()
	return cmd, nil
}
