package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/secureenv"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

type sdkPlatform struct {
	profile settings.ResolvedPlatform
}

func newSDKPlatform(profile settings.ResolvedPlatform) *sdkPlatform {
	return &sdkPlatform{profile: profile}
}

func (p *sdkPlatform) Discover(context.Context) (contest.Discovery, error) {
	return platformDiscovery(), nil
}

func (p *sdkPlatform) ProjectTool(_ string, def contest.Tool) (tool.CoreTool, error) {
	unique := fields("unique_code")
	switch def.Name {
	case "list_challenges":
		return ctxSpec(def.Name, def.Description, nil, func(ctx context.Context, _ args) (any, error) {
			challenges, err := p.listChallenges(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{"challenges": challenges}, nil
		}), nil
	case "start_challenge":
		return ctxSpec(def.Name, def.Description, unique, func(ctx context.Context, a args) (any, error) {
			return p.operation(ctx, "start_challenge", map[string]any{"unique_code": a["unique_code"]})
		}), nil
	case "request_hint":
		return ctxSpec(def.Name, def.Description, unique, func(ctx context.Context, a args) (any, error) {
			return p.operation(ctx, "get_hint", map[string]any{"unique_code": a["unique_code"]})
		}), nil
	case "submit_flag":
		return ctxSpec(def.Name, def.Description, fields("unique_code", "flag"), func(ctx context.Context, a args) (any, error) {
			return p.operation(ctx, "submit_flag", map[string]any{"unique_code": a["unique_code"], "flag": a["flag"]})
		}), nil
	case "close_challenge":
		return ctxSpec(def.Name, def.Description, unique, func(ctx context.Context, a args) (any, error) {
			return p.operation(ctx, "close_challenge", map[string]any{"unique_code": a["unique_code"]})
		}), nil
	default:
		return nil, errors.New("比赛 SDK 没有该工具")
	}
}

func (p *sdkPlatform) SyncEvents(ctx context.Context, cursor string, wait time.Duration, _ int) (*contest.EventBatch, error) {
	challenges, err := p.listChallenges(ctx)
	if err != nil {
		return nil, err
	}
	batch, err := snapshotEventBatch(challenges)
	if err != nil {
		return nil, err
	}
	if batch.Cursor == cursor && cursor != "" {
		batch.Events = []contest.PlatformEvent{}
		if !waitForPlatformPoll(ctx, wait) {
			return nil, ctx.Err()
		}
	}
	return batch, nil
}

func (p *sdkPlatform) DownloadPublicFile(context.Context, string, string, func(int64, int64)) (contest.PublicDownloadResult, error) {
	return contest.PublicDownloadResult{}, errors.New("比赛 SDK 接入不提供通用附件下载")
}

func (p *sdkPlatform) Close() error { return nil }

func (p *sdkPlatform) listChallenges(ctx context.Context) ([]map[string]any, error) {
	value, err := p.operation(ctx, "list_challenges", map[string]any{})
	if err != nil {
		return nil, err
	}
	items, ok := value.([]any)
	if !ok {
		return nil, errors.New("比赛 SDK 的题目列表格式无效")
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("比赛 SDK 的题目项格式无效")
		}
		out = append(out, object)
	}
	return out, nil
}

func (p *sdkPlatform) operation(ctx context.Context, operation string, args map[string]any) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	request, err := json.Marshal(map[string]any{
		"base_url": p.profile.Endpoint, "token": p.profile.Token,
		"skip_vpn_check": p.profile.SkipVPNCheck, "operation": operation, "args": args,
	})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, p.profile.Python, "-c", sdkBridge)
	cmd.Stdin = bytes.NewReader(request)
	cmd.Env = secureenv.Sanitize(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	if stdout.Len() > maxPlatformResponse {
		return nil, errors.New("比赛 SDK 返回过大")
	}
	var response struct {
		OK      bool   `json:"ok"`
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
		Data    any    `json:"data"`
	}
	if stdout.Len() > 0 {
		decoder := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
		decoder.UseNumber()
		_ = decoder.Decode(&response)
	}
	if runErr != nil && !response.OK && response.Message == "" {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 500 {
			detail = prefixUTF8(detail, 500)
		}
		if detail != "" {
			return nil, fmt.Errorf("比赛 SDK 执行失败：%s", detail)
		}
		return nil, errors.New("比赛 SDK 执行失败")
	}
	if !response.OK {
		message := strings.TrimSpace(response.Message)
		if message == "" {
			message = response.Type
		}
		if response.Code != "" {
			return nil, fmt.Errorf("比赛 SDK %s：%s", response.Code, message)
		}
		if message != "" {
			return nil, fmt.Errorf("比赛 SDK：%s", message)
		}
		return nil, errors.New("比赛 SDK 未返回有效结果")
	}
	return response.Data, nil
}

// sdkBridge is a fixed internal bridge, not a public subprocess protocol. It
// invokes the official Python SDK directly and exchanges one JSON result over
// stdout; the Token is passed on stdin and never appears in argv or errors.
const sdkBridge = `
import json, sys
try:
    from tsec_benchmark import TSecBenchmark
    request = json.load(sys.stdin)
    def clean(value):
        if value is None or isinstance(value, (str, int, float, bool)):
            return value
        if isinstance(value, (list, tuple)):
            return [clean(item) for item in value]
        if isinstance(value, dict):
            return {str(key): clean(item) for key, item in value.items()}
        if hasattr(value, "model_dump"):
            return clean(value.model_dump())
        if hasattr(value, "dict"):
            return clean(value.dict())
        if hasattr(value, "__dict__"):
            return clean(vars(value))
        return str(value)
    with TSecBenchmark(
        base_url=request["base_url"],
        token=request["token"],
        auto_check_vpn=not bool(request.get("skip_vpn_check", False)),
    ) as client:
        operation = request["operation"]
        args = request.get("args", {})
        if operation == "list_challenges":
            result = client.list_challenges()
        elif operation == "start_challenge":
            result = client.start_challenge(args["unique_code"])
        elif operation == "get_hint":
            result = client.get_hint(args["unique_code"])
        elif operation == "submit_flag":
            result = client.submit_flag(args["unique_code"], args["flag"])
        elif operation == "close_challenge":
            result = client.close_challenge(args["unique_code"])
        else:
            raise ValueError("unsupported SDK operation")
    print(json.dumps({"ok": True, "data": clean(result)}, ensure_ascii=False))
except Exception as exc:
    print(json.dumps({
        "ok": False,
        "type": type(exc).__name__,
        "code": getattr(exc, "code", "") or "",
        "message": str(exc),
    }, ensure_ascii=False))
`
