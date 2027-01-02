package runtime

import (
	"context"
	"os/exec"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/environment"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/toolmcp"
)

// sandboxProxyFor keeps Automatic projects that own a VPN on their direct
// project route. Other projects may opt into the configured public egress
// proxy without changing the service or VPN process environment.
func sandboxProxyFor(mode string, vpnConfigured bool, proxy string) string {
	if mode == "auto" && vpnConfigured {
		return ""
	}
	return strings.TrimSpace(proxy)
}

func (r *Engine) sandboxProxy() string {
	vpnConfigured := false
	if r.vpn != nil {
		vpnConfigured = r.vpn.Status().Configured
	}
	mode := ""
	if r.P != nil {
		mode = r.P.Info.Mode
	}
	return sandboxProxyFor(mode, vpnConfigured, r.Config.Limits.Proxy)
}

// environmentRunner gives local stdio MCP servers the same platform,
// application, project, and session scratch boundary as Bash. No host PATH or
// supervisor environment is inherited.
func (r *Engine) environmentRunner(s project.Session) toolmcp.CommandRunner {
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
			Proxy:      r.sandboxProxy(),
		}, executable, args...)
	}
}

func (r *Engine) clearSessionScratch(id string) {
	if r.Config.Tools.Runtime != nil {
		_ = r.Config.Tools.Runtime.RemoveSessionScratch(r.P.Dir, id)
	}
}

func (r *Engine) clearProjectScratch() {
	if r.Config.Tools.Runtime != nil {
		_ = r.Config.Tools.Runtime.RemoveProjectScratch(r.P.Dir)
	}
}
