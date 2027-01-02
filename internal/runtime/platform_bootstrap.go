package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

const (
	maxPlatformProbeBytes = 4 << 20
	tsecBenchCapacity     = 3
)

// ensureDiscoveredAPIPlatform performs a bounded, read-only probe of the API
// already configured by the operator. A recognized platform is compiled into
// the same declarative profile Main would otherwise author from documentation.
func (r *Engine) ensureDiscoveredAPIPlatform(ctx context.Context, server string) (bool, error) {
	kind, _ := settings.SplitPlatformKey(server)
	if kind != settings.AccessAPI {
		return false, nil
	}
	if profile, configured, err := r.platformProfile(server); err != nil || configured {
		if err == nil && configured {
			err = r.configureDiscoveredCapacity(profile.Title, tsecBenchCapacity)
		}
		return configured, err
	}
	value, err, _ := r.platformDiscovery.Do(r.P.Info.ID+"\x00"+server, func() (any, error) {
		if profile, configured, err := r.platformProfile(server); err != nil || configured {
			if err == nil && configured {
				err = r.configureDiscoveredCapacity(profile.Title, tsecBenchCapacity)
			}
			return configured, err
		}
		resolved, err := r.Config.ResolvePlatform(server)
		if err != nil {
			return false, err
		}
		profile, capacity, matched, err := discoverAPIPlatform(ctx, r.Config, server, resolved, r.platformHealthProbe)
		if err != nil || !matched {
			return false, err
		}
		raw, err := json.Marshal(profile)
		if err != nil {
			return false, err
		}
		parsed, digest, err := parsePlatformProfile(server, raw)
		if err != nil {
			return false, err
		}
		if err := r.savePlatformProfile(server, parsed, digest); err != nil {
			return false, err
		}
		if err := r.configureDiscoveredCapacity(profile.Title, capacity); err != nil {
			return false, err
		}
		_ = r.P.Emit("platform_profile_discovered", "", r.P.Info.MainID, marshal(map[string]any{
			"server": server, "platform": profile.Title, "capacity": capacity, "digest": digest,
		}))
		r.signal()
		pulse(r.platformWake)
		return true, nil
	})
	if err != nil {
		return false, err
	}
	return value.(bool), nil
}

func (r *Engine) configureDiscoveredCapacity(platform string, capacity int) error {
	if platform != "TSecBench" || capacity <= 0 {
		return nil
	}
	maxEnvironments, leaseMS, err := r.EnvironmentPolicy()
	if err != nil {
		return err
	}
	// Never overwrite an explicit operator/Main capacity. Discovery only fills
	// the unconfigured state, including when another project already saved the
	// shared profile.
	if maxEnvironments == 0 {
		return r.ConfigureEnvironmentPolicy(int64(capacity), leaseMS)
	}
	return nil
}

func (r *Engine) requiresBenchmarkVPN(server string) bool {
	profile, configured, err := r.platformProfile(server)
	return err == nil && configured && profile.Title == "TSecBench"
}

func discoverAPIPlatform(ctx context.Context, cfg settings.Config, server string, resolved settings.ResolvedPlatform, healthProbe func(context.Context, *http.Client) error) (contest.Profile, int, bool, error) {
	client, err := probeHTTPClient(cfg)
	if err != nil {
		return contest.Profile{}, 0, false, err
	}
	matched := probeTSecBenchOpenAPI(ctx, client, resolved.Endpoint, resolved.Token)
	if !matched {
		matched, err = probeTSecBenchChallenges(ctx, client, resolved.Endpoint, resolved.Token)
	}
	if err != nil || !matched {
		return contest.Profile{}, 0, false, err
	}
	if healthProbe != nil {
		if err := healthProbe(ctx, client); err != nil {
			return contest.Profile{}, 0, false, err
		}
	}
	return tsecBenchProfile(), tsecBenchCapacity, true, nil
}

func probeHTTPClient(cfg settings.Config) (*http.Client, error) {
	transport, err := cfg.Limits.Transport()
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: transport,
		Timeout:   12 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) == 0 {
				return nil
			}
			first := via[0].URL
			if len(via) >= 4 || !strings.EqualFold(first.Scheme, req.URL.Scheme) || !strings.EqualFold(first.Host, req.URL.Host) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}, nil
}

func probeTSecBenchOpenAPI(ctx context.Context, client *http.Client, endpoint, token string) bool {
	for _, target := range probeOpenAPICandidates(endpoint) {
		status, body, err := platformProbeRequest(ctx, client, http.MethodGet, target, token)
		if err != nil || status != http.StatusOK {
			continue
		}
		var document struct {
			Info struct {
				Title string `json:"title"`
			} `json:"info"`
			Paths map[string]json.RawMessage `json:"paths"`
		}
		if json.Unmarshal(body, &document) != nil {
			continue
		}
		required := []string{
			"/openapi/v1/challenges",
			"/openapi/v1/challenges/start",
			"/openapi/v1/challenges/hint",
			"/openapi/v1/challenges/submit",
			"/openapi/v1/challenges/close",
		}
		all := true
		for _, path := range required {
			if _, ok := document.Paths[path]; !ok {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

func probeTSecBenchChallenges(ctx context.Context, client *http.Client, endpoint, token string) (bool, error) {
	target := appendProbePath(endpoint, "/openapi/v1/challenges")
	status, body, err := platformProbeRequest(ctx, client, http.MethodGet, target, token)
	if err != nil {
		return false, err
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return false, errors.New("TSecBench 探测鉴权失败，请检查 BENCHMARK_TOKEN")
	case http.StatusNotFound:
		return false, nil
	case http.StatusOK:
	default:
		return false, fmt.Errorf("TSecBench 探测返回 HTTP %d", status)
	}
	var challenges []map[string]any
	if json.Unmarshal(body, &challenges) != nil {
		return false, nil
	}
	if len(challenges) == 0 {
		// The exact read-only path plus an empty JSON array is still the formal
		// API signature; avoid guessing from arbitrary vendor names.
		return true, nil
	}
	for _, item := range challenges {
		if _, ok := item["unique_code"].(string); !ok {
			return false, nil
		}
		if _, ok := item["flag_count"].(float64); !ok {
			return false, nil
		}
	}
	return true, nil
}

// The benchmark task explicitly makes this internal health endpoint the
// mandatory VPN preflight. It is intentionally contacted without the
// BENCHMARK_TOKEN header.
func probeTSecBenchVPN(ctx context.Context, client *http.Client) error {
	status, body, err := platformProbeRequest(ctx, client, http.MethodGet, "http://10.0.100.58", "")
	if err != nil {
		return errors.New("TSecBench VPN 联通预检失败：无法访问内网健康地址")
	}
	if status != http.StatusOK {
		return fmt.Errorf("TSecBench VPN 联通预检失败：HTTP %d", status)
	}
	var health struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(body, &health) != nil || health.Status != "ok" {
		return errors.New("TSecBench VPN 联通预检失败：健康地址状态不是 ok")
	}
	return nil
}

func platformProbeRequest(ctx context.Context, client *http.Client, method, target, token string) (int, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Accept", "application/json")
	if strings.TrimSpace(token) != "" {
		request.Header.Set("BENCHMARK_TOKEN", token)
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxPlatformProbeBytes+1))
	if err != nil {
		return 0, nil, err
	}
	if len(body) > maxPlatformProbeBytes {
		return 0, nil, errors.New("平台探测响应超过 4 MiB")
	}
	return response.StatusCode, body, nil
}

func probeOpenAPICandidates(endpoint string) []string {
	base := appendProbePath(endpoint, "/openapi.json")
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return []string{base}
	}
	root := *parsed
	root.Path = "/openapi.json"
	root.RawPath = ""
	other := root.String()
	if other == base {
		return []string{base}
	}
	return []string{base, other}
}

func appendProbePath(endpoint, suffix string) string {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return strings.TrimRight(endpoint, "/") + suffix
	}
	path := strings.TrimRight(parsed.Path, "/")
	if strings.HasSuffix(path, "/openapi/v1") && strings.HasPrefix(suffix, "/openapi/v1/") {
		path += strings.TrimPrefix(suffix, "/openapi/v1")
	} else {
		path += suffix
	}
	parsed.Path = path
	parsed.RawPath = ""
	return parsed.String()
}

func tsecBenchProfile() contest.Profile {
	readOnly := func() map[string]any {
		return map[string]any{"readOnlyHint": true, "destructiveHint": false}
	}
	stringProperty := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	uniqueCode := map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{"unique_code": stringProperty("TSecBench 题目唯一标识")},
		"required":   []any{"unique_code"},
	}
	return contest.Profile{
		Version: contest.ProfileVersion, Title: "TSecBench", Transport: contest.TransportHTTP,
		Auth: &contest.ProfileAuth{In: "header", Name: "BENCHMARK_TOKEN"},
		Tools: []contest.ProfileTool{
			{
				Tool: contest.Tool{
					Name: "list_challenges", Description: "列出当前 TSecBench 任务中的题目、作答进度与容器状态。只读。",
					InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
					Annotations: readOnly(),
				},
				Call: contest.ProfileCall{HTTP: &contest.HTTPCall{Method: http.MethodGet, Path: "/openapi/v1/challenges"}},
			},
			{
				Tool: contest.Tool{
					Name: "start_challenge", Description: "启动指定 TSecBench 题目容器并返回 VPN 内直连地址；同一时间最多 3 道。",
					InputSchema: uniqueCode,
					Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false},
				},
				Call: contest.ProfileCall{HTTP: &contest.HTTPCall{
					Method: http.MethodPost, Path: "/openapi/v1/challenges/start",
					Query: map[string]any{"unique_code": map[string]any{"$arg": "unique_code"}},
				}},
			},
			{
				Tool: contest.Tool{
					Name: "get_challenge_hint", Description: "读取指定 TSecBench 题目提示；会按该题配置扣减后续得分。",
					InputSchema: uniqueCode,
					Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true},
				},
				Call: contest.ProfileCall{HTTP: &contest.HTTPCall{
					Method: http.MethodGet, Path: "/openapi/v1/challenges/hint",
					Query: map[string]any{"unique_code": map[string]any{"$arg": "unique_code"}},
				}},
			},
			{
				Tool: contest.Tool{
					Name: "submit_challenge_flag", Description: "向 TSecBench 提交一道题的 Flag 并返回判定与累计进度。",
					InputSchema: map[string]any{
						"type": "object", "additionalProperties": false,
						"properties": map[string]any{
							"unique_code": stringProperty("TSecBench 题目唯一标识"),
							"flag":        stringProperty("待提交的完整 Flag"),
						},
						"required": []any{"unique_code", "flag"},
					},
					Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false},
				},
				Call: contest.ProfileCall{HTTP: &contest.HTTPCall{
					Method: http.MethodPost, Path: "/openapi/v1/challenges/submit",
					Body: map[string]any{
						"unique_code": map[string]any{"$arg": "unique_code"},
						"flag":        map[string]any{"$arg": "flag"},
					},
				}},
			},
			{
				Tool: contest.Tool{
					Name: "close_challenge", Description: "关闭指定 TSecBench 题目容器并释放环境名额。",
					InputSchema: uniqueCode,
					Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true},
				},
				Call: contest.ProfileCall{HTTP: &contest.HTTPCall{
					Method: http.MethodPost, Path: "/openapi/v1/challenges/close",
					Query: map[string]any{"unique_code": map[string]any{"$arg": "unique_code"}},
				}},
			},
		},
		Bindings: contest.ProfileBindings{
			Snapshot: &contest.SnapshotBinding{
				Method: "list_challenges", ItemsPath: "", IDPath: "/unique_code",
				NamePath: "/unique_code", DifficultyPath: "/difficulty",
			},
			Submission: &contest.SubmissionBinding{
				Method: "submit_challenge_flag", FlagPath: "/flag", ChallengePath: "/unique_code",
				VerdictPath: "/correct", AcceptedValues: []string{"true"}, RejectedValues: []string{"false"},
			},
			Hint: &contest.HintBinding{
				Method: "get_challenge_hint", ChallengePath: "/unique_code",
				CostType: "unknown", CostNote: "TSecBench 的提示扣分比例按题目配置且接口不返回成本。",
			},
			Progress: &contest.ProgressBinding{
				FlagCount: "/flag_count", CorrectFlagCount: "/correct_flag_count",
				Completed: "/is_completed", TotalScore: "/total_score",
			},
		},
	}
}
