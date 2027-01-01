package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

const maxPlatformResponse = 8 << 20

type apiPlatform struct {
	profile settings.ResolvedPlatform
	client  *http.Client
}

func newAPIPlatform(profile settings.ResolvedPlatform) *apiPlatform {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return &apiPlatform{profile: profile, client: &http.Client{Transport: transport, Timeout: 45 * time.Second}}
}

func platformDiscovery() contest.Discovery {
	unique := fields("unique_code")
	eventSchema := map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{
			"cursor":  map[string]any{"type": "string"},
			"wait_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": 30000},
			"limit":   map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
		},
	}
	return contest.Discovery{Tools: []contest.Tool{
		{Name: contest.EventStreamTool, Description: "Runtime 使用的比赛快照事件流。", InputSchema: eventSchema,
			Annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false}},
		{Name: "list_challenges", Description: "列出比赛任务中的全部题目和当前多 Flag 进度。",
			InputSchema: schemaFor(nil), Annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false}},
		{Name: "start_challenge", Description: "启动一道题的靶场容器，返回容器直连地址。", InputSchema: schemaFor(unique)},
		{Name: "request_hint", Description: "兑换一道题的提示；平台可能按比例扣分。", InputSchema: schemaFor(unique)},
		{Name: "submit_flag", Description: "提交一道题的一个 Flag，返回判定和多 Flag 进度。",
			InputSchema: schemaFor(fields("unique_code", "flag"))},
		{Name: "close_challenge", Description: "关闭一道题的靶场容器并释放资源。", InputSchema: schemaFor(unique)},
	}}
}

func (p *apiPlatform) Discover(context.Context) (contest.Discovery, error) {
	return platformDiscovery(), nil
}

func (p *apiPlatform) ProjectTool(_ string, def contest.Tool) (tool.CoreTool, error) {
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
			return p.postQuery(ctx, "/openapi/v1/challenges/start", a["unique_code"])
		}), nil
	case "request_hint":
		return ctxSpec(def.Name, def.Description, unique, func(ctx context.Context, a args) (any, error) {
			return p.getQuery(ctx, "/openapi/v1/challenges/hint", a["unique_code"])
		}), nil
	case "submit_flag":
		return ctxSpec(def.Name, def.Description, fields("unique_code", "flag"), func(ctx context.Context, a args) (any, error) {
			return p.submitFlag(ctx, a["unique_code"], a["flag"])
		}), nil
	case "close_challenge":
		return ctxSpec(def.Name, def.Description, unique, func(ctx context.Context, a args) (any, error) {
			return p.postQuery(ctx, "/openapi/v1/challenges/close", a["unique_code"])
		}), nil
	default:
		return nil, errors.New("比赛 API 没有该工具")
	}
}

func (p *apiPlatform) SyncEvents(ctx context.Context, cursor string, wait time.Duration, _ int) (*contest.EventBatch, error) {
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

func (p *apiPlatform) DownloadPublicFile(context.Context, string, string, func(int64, int64)) (contest.PublicDownloadResult, error) {
	return contest.PublicDownloadResult{}, errors.New("比赛 API 接入不提供通用附件下载")
}

func (p *apiPlatform) Close() error {
	p.client.CloseIdleConnections()
	return nil
}

func (p *apiPlatform) listChallenges(ctx context.Context) ([]map[string]any, error) {
	value, err := p.call(ctx, http.MethodGet, "/openapi/v1/challenges", nil, nil)
	if err != nil {
		return nil, err
	}
	items, ok := value.([]any)
	if !ok {
		return nil, errors.New("比赛 API 的题目列表格式无效")
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("比赛 API 的题目项格式无效")
		}
		out = append(out, object)
	}
	return out, nil
}

func (p *apiPlatform) getQuery(ctx context.Context, path, uniqueCode string) (any, error) {
	query := url.Values{"unique_code": []string{uniqueCode}}
	return p.call(ctx, http.MethodGet, path, query, nil)
}

func (p *apiPlatform) postQuery(ctx context.Context, path, uniqueCode string) (any, error) {
	query := url.Values{"unique_code": []string{uniqueCode}}
	return p.call(ctx, http.MethodPost, path, query, nil)
}

func (p *apiPlatform) submitFlag(ctx context.Context, uniqueCode, flag string) (any, error) {
	body, err := json.Marshal(map[string]string{"unique_code": uniqueCode, "flag": flag})
	if err != nil {
		return nil, err
	}
	return p.call(ctx, http.MethodPost, "/openapi/v1/challenges/submit", nil, body)
}

func (p *apiPlatform) call(ctx context.Context, method, path string, query url.Values, body []byte) (any, error) {
	endpoint := strings.TrimRight(p.profile.Endpoint, "/") + path
	if strings.HasSuffix(strings.TrimRight(p.profile.Endpoint, "/"), "/openapi/v1") {
		endpoint = strings.TrimRight(p.profile.Endpoint, "/") + strings.TrimPrefix(path, "/openapi/v1")
	}
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, errors.New("比赛 API 地址无效")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("BENCHMARK_TOKEN", p.profile.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("比赛 API 连接失败")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxPlatformResponse+1))
	if err != nil {
		return nil, errors.New("读取比赛 API 返回失败")
	}
	if len(raw) > maxPlatformResponse {
		return nil, errors.New("比赛 API 返回过大")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, decodePlatformAPIError(resp.StatusCode, raw)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, errors.New("比赛 API 返回不是有效 JSON")
	}
	return value, nil
}

func decodePlatformAPIError(status int, raw []byte) error {
	var payload struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &payload)
	if payload.Code != "" {
		if payload.Message != "" {
			return fmt.Errorf("比赛 API %s：%s", payload.Code, payload.Message)
		}
		return fmt.Errorf("比赛 API %s", payload.Code)
	}
	return fmt.Errorf("比赛 API 请求失败（HTTP %d）", status)
}
