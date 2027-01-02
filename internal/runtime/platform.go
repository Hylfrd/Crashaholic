package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

// platformSession is the runtime-facing access contract. It normalizes tool
// discovery, capability invocation and the canonical event stream. The current
// implementation wraps the MCP client; API and SDK adapters implement this
// same boundary and therefore feed the existing event, submission, Hint and
// auto-admission workflow without a second Engine.
type platformSession interface {
	Discover(context.Context) (contest.Discovery, error)
	ProjectTool(server string, def contest.Tool) (tool.CoreTool, error)
	Call(context.Context, string, map[string]any) (any, error)
	SyncEvents(ctx context.Context, cursor string, wait time.Duration, limit int) (*contest.EventBatch, error)
	DownloadPublicFile(ctx context.Context, rawURL, target string, progress func(offset, total int64)) (contest.PublicDownloadResult, error)
	Close() error
}

type mcpPlatformSession struct {
	*contest.Client
}

func (s mcpPlatformSession) Call(ctx context.Context, name string, args map[string]any) (any, error) {
	result, err := s.Client.CallTool(ctx, name, args)
	if err != nil {
		return nil, err
	}
	value, dataErr := result.Data()
	if result.IsError {
		message := "platform operation returned an error"
		callErr := &contest.ProfileCallError{Transport: "mcp", Message: message, Data: value}
		if dataErr == nil {
			if code, msg := platformErrorSummary(value); msg != "" {
				callErr.Code, callErr.Message = code, msg
			}
		}
		return nil, callErr
	}
	return value, dataErr
}

type PlatformCheck struct {
	Tools      int
	Challenges int
}

func CheckPlatform(ctx context.Context, cfg settings.Config, server string) (PlatformCheck, error) {
	kind, _ := settings.SplitPlatformKey(server)
	if kind == settings.AccessAPI || kind == settings.AccessSDK {
		return checkProfilePlatform(ctx, cfg, server)
	}
	session, err := openPlatformFromConfig(ctx, cfg, server)
	if err != nil {
		return PlatformCheck{}, err
	}
	defer session.Close()
	discovery, err := session.Discover(ctx)
	if err != nil {
		return PlatformCheck{}, err
	}
	if kind == settings.AccessMCP {
		return PlatformCheck{Tools: len(discovery.Tools)}, nil
	}
	batch, err := session.SyncEvents(ctx, "", 0, 100)
	if err != nil {
		return PlatformCheck{}, err
	}
	return PlatformCheck{Challenges: len(batch.Events)}, nil
}

func checkProfilePlatform(ctx context.Context, cfg settings.Config, server string) (PlatformCheck, error) {
	path, err := platformProfilePath(cfg.Root, server)
	if err != nil {
		return PlatformCheck{}, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return PlatformCheck{}, errors.New("尚未生成 platform profile，无法验证连接")
	}
	if err != nil {
		return PlatformCheck{}, err
	}
	profile, _, err := loadPlatformProfile(server, raw)
	if err != nil {
		return PlatformCheck{}, err
	}
	client, err := openProfileClient(cfg, server, profile)
	if err != nil {
		return PlatformCheck{}, err
	}
	defer client.Close()
	discovery, err := client.Discover(ctx)
	if err != nil {
		return PlatformCheck{}, err
	}
	check := PlatformCheck{Tools: len(discovery.Tools)}
	if binding := profile.Bindings.Snapshot; binding != nil {
		items, err := collectSnapshotItems(ctx, client, platformSourceBindingFromContest(binding))
		if err != nil {
			return PlatformCheck{}, err
		}
		check.Challenges = len(items)
		return check, nil
	}
	for _, item := range profile.Tools {
		if item.Annotations["readOnlyHint"] != true || item.Annotations["destructiveHint"] == true || len(requiredFields(item.Tool)) != 0 {
			continue
		}
		if _, err := client.Call(ctx, item.Name, map[string]any{}); err != nil {
			return PlatformCheck{}, fmt.Errorf("平台只读验证失败：%w", err)
		}
		return check, nil
	}
	return PlatformCheck{}, errors.New("平台 profile 尚未绑定只读题目列表，也没有无必填参数的只读操作，无法验证连接")
}

// platformAccessConfig prefers the live on-disk access configuration. A
// project opened before the operator edited config/api.toml used to keep the
// old endpoints, environment names and credentials forever; access operations
// now see the latest configuration while the project is running.
func (r *Engine) platformAccessConfig(server string) settings.Config {
	r.mu.Lock()
	cfg := r.Config
	r.mu.Unlock()
	if latest, err := settings.Load(cfg.Root); err == nil && latest.PlatformExists(server) {
		return latest
	}
	return cfg
}

func (r *Engine) openPlatform(ctx context.Context, server string) (platformSession, error) {
	cfg := r.platformAccessConfig(server)
	kind, id := settings.SplitPlatformKey(server)
	if kind == settings.AccessMCP {
		return openPlatformFromConfig(ctx, cfg, server)
	}
	if kind == settings.AccessAdapter {
		record, ok, err := r.activeAdapter(id)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errors.New("项目 Adapter 尚未激活")
		}
		client, err := r.openAdapterClient(ctx, id, record.Manifest, record.Directory)
		if err != nil {
			return nil, err
		}
		return mcpPlatformSession{Client: client}, nil
	}
	profile, ok, err := r.platformProfile(server)
	if err != nil {
		return nil, err
	}
	if !ok {
		return &pendingProfilePlatform{server: server, id: id, kind: kind}, nil
	}
	client, err := openProfileClient(cfg, server, profile)
	if err != nil {
		return nil, err
	}
	return profilePlatformSession{ProfileClient: client}, nil
}

func openProfileClient(cfg settings.Config, server string, profile contest.Profile) (*contest.ProfileClient, error) {
	resolved, err := cfg.ResolvePlatform(server)
	if err != nil {
		return nil, err
	}
	secrets := map[string]string{}
	for _, reference := range profile.Credentials {
		resolution, err := settings.ResolveSecret(cfg.Root, reference.Env)
		if err != nil {
			return nil, err
		}
		value := resolution.Value
		if value == "" {
			return nil, fmt.Errorf("平台凭据环境变量 %s 尚未设置", reference.Env)
		}
		secrets[reference.Name] = value
	}
	if profile.Auth != nil {
		value := resolved.Token
		if profile.Auth.Secret != "" {
			value = secrets[profile.Auth.Secret]
		}
		if strings.TrimSpace(value) == "" {
			return nil, errors.New("平台接入尚未设置 Token")
		}
	}
	return contest.OpenProfile(profile, contest.ProfileConnection{
		Endpoint: resolved.Endpoint, Token: resolved.Token, Python: resolved.Python, Secrets: secrets,
	})
}

func openPlatformFromConfig(ctx context.Context, cfg settings.Config, server string) (platformSession, error) {
	kind, _ := settings.SplitPlatformKey(server)
	switch kind {
	case settings.AccessAPI, settings.AccessSDK:
		return nil, errors.New("该平台接入需要先在项目内导入或生成 platform profile")
	default:
		client, err := cfg.OpenContest(ctx, server)
		if err != nil {
			return nil, err
		}
		return mcpPlatformSession{Client: client}, nil
	}
}

// profilePlatformSession exposes a declarative HTTP/Python profile through the
// same operation catalogue consumed for MCP. The underlying ProfileClient owns
// transport, authentication and bounded decoding.
type profilePlatformSession struct {
	*contest.ProfileClient
}

func (s profilePlatformSession) SyncEvents(context.Context, string, time.Duration, int) (*contest.EventBatch, error) {
	return nil, errors.New("platform profile uses the bound snapshot source")
}

// pendingProfilePlatform still exposes the two profile authoring tools to Main
// while keeping all platform operations unavailable until a validated profile
// exists.
type pendingProfilePlatform struct {
	server, id, kind string
}

func (p *pendingProfilePlatform) Discover(context.Context) (contest.Discovery, error) {
	return contest.Discovery{Tools: []contest.Tool{}}, nil
}
func (p *pendingProfilePlatform) ProjectTool(string, contest.Tool) (tool.CoreTool, error) {
	return nil, errors.New("platform profile is not configured")
}
func (p *pendingProfilePlatform) Call(context.Context, string, map[string]any) (any, error) {
	return nil, errors.New("platform profile is not configured")
}
func (p *pendingProfilePlatform) SyncEvents(context.Context, string, time.Duration, int) (*contest.EventBatch, error) {
	return nil, errors.New("platform profile is not configured")
}
func (p *pendingProfilePlatform) DownloadPublicFile(context.Context, string, string, func(int64, int64)) (contest.PublicDownloadResult, error) {
	return contest.PublicDownloadResult{}, errors.New("platform profile is not configured")
}
func (p *pendingProfilePlatform) Close() error { return nil }

func platformErrorSummary(value any) (code, message string) {
	object, _ := value.(map[string]any)
	if object == nil {
		return "", ""
	}
	for _, key := range []string{"code", "error_code", "errorCode", "type"} {
		if text, ok := object[key].(string); ok {
			code = text
			break
		}
	}
	for _, key := range []string{"message", "msg", "detail", "error"} {
		if text, ok := object[key].(string); ok {
			message = text
			break
		}
	}
	return code, message
}
