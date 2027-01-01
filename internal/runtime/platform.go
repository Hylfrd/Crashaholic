package runtime

import (
	"context"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
)

// platformSession is the runtime-facing access contract. It normalizes tool
// discovery, capability invocation and the canonical event stream. The current
// implementation wraps the MCP client; API and SDK adapters implement this
// same boundary and therefore feed the existing event, submission, Hint and
// auto-admission workflow without a second Runtime.
type platformSession interface {
	Discover(context.Context) (contest.Discovery, error)
	ProjectTool(server string, def contest.Tool) (tool.CoreTool, error)
	SyncEvents(ctx context.Context, cursor string, wait time.Duration, limit int) (*contest.EventBatch, error)
	DownloadPublicFile(ctx context.Context, rawURL, target string, progress func(offset, total int64)) (contest.PublicDownloadResult, error)
	Close() error
}

type mcpPlatformSession struct {
	*contest.Client
}

func (r *Runtime) openPlatform(ctx context.Context, server string) (platformSession, error) {
	client, err := r.openContest(ctx, server)
	if err != nil {
		return nil, err
	}
	return mcpPlatformSession{Client: client}, nil
}
