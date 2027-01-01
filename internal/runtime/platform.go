package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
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

type PlatformCheck struct {
	Tools      int
	Challenges int
}

func CheckPlatform(ctx context.Context, cfg settings.Config, server string) (PlatformCheck, error) {
	session, err := openPlatformFromConfig(ctx, cfg, server)
	if err != nil {
		return PlatformCheck{}, err
	}
	defer session.Close()
	discovery, err := session.Discover(ctx)
	if err != nil {
		return PlatformCheck{}, err
	}
	kind, _ := settings.SplitPlatformKey(server)
	if kind == settings.AccessMCP {
		return PlatformCheck{Tools: len(discovery.Tools)}, nil
	}
	batch, err := session.SyncEvents(ctx, "", 0, 100)
	if err != nil {
		return PlatformCheck{}, err
	}
	return PlatformCheck{Challenges: len(batch.Events)}, nil
}

func (r *Runtime) openPlatform(ctx context.Context, server string) (platformSession, error) {
	r.mu.Lock()
	cfg := r.Config
	r.mu.Unlock()
	return openPlatformFromConfig(ctx, cfg, server)
}

func openPlatformFromConfig(ctx context.Context, cfg settings.Config, server string) (platformSession, error) {
	kind, _ := settings.SplitPlatformKey(server)
	switch kind {
	case settings.AccessAPI, settings.AccessSDK:
		resolved, err := cfg.ResolvePlatform(server)
		if err != nil {
			return nil, err
		}
		if resolved.Token == "" {
			return nil, errors.New("比赛接入尚未设置 Token")
		}
		if kind == settings.AccessAPI {
			return newAPIPlatform(resolved), nil
		}
		return newSDKPlatform(resolved), nil
	default:
		client, err := cfg.OpenContest(ctx, server)
		if err != nil {
			return nil, err
		}
		return mcpPlatformSession{Client: client}, nil
	}
}
