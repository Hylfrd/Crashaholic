package settings

import (
	"errors"
	"net/url"
	"strings"
	"time"
)

const (
	BenchmarkProviderTSecBench = "tsecbench"
	benchmarkCredentialID      = "benchmark-tsecbench"
)

type BenchmarkConfig struct {
	Provider              string `toml:"provider"`
	BaseURL               string `toml:"base_url"`
	Deadline              string `toml:"deadline,omitempty"`
	MaxEnvironments       int    `toml:"max_environments"`
	MaxSolvers            int    `toml:"max_solvers"`
	DefaultCompletionRule string `toml:"default_completion_rule"`
	DefaultHintLimit      int    `toml:"default_hint_limit"`
	PollSeconds           int    `toml:"poll_seconds"`
}

func DefaultBenchmarkConfig() BenchmarkConfig {
	return BenchmarkConfig{
		Provider:              BenchmarkProviderTSecBench,
		MaxEnvironments:       3,
		MaxSolvers:            4,
		DefaultCompletionRule: "provider",
		DefaultHintLimit:      0,
		PollSeconds:           20,
	}
}

func (b *BenchmarkConfig) Normalize() {
	b.Provider = strings.TrimSpace(b.Provider)
	b.BaseURL = strings.TrimRight(strings.TrimSpace(b.BaseURL), "/")
	b.Deadline = strings.TrimSpace(b.Deadline)
	b.DefaultCompletionRule = strings.TrimSpace(b.DefaultCompletionRule)
}

func (b BenchmarkConfig) Validate() error {
	if b.Provider != BenchmarkProviderTSecBench {
		return errors.New("自动评测 Provider 当前只支持 tsecbench")
	}
	if b.BaseURL != "" {
		u, err := url.Parse(b.BaseURL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackURLHost(u.Hostname())) {
			return errors.New("评测服务地址须为 HTTPS；本机测试可使用 loopback HTTP，且不得包含凭据、查询或片段")
		}
	}
	if b.Deadline != "" {
		if _, err := time.Parse(time.RFC3339, b.Deadline); err != nil {
			return errors.New("评测截止时间须为空或 RFC3339 时间")
		}
	}
	if b.MaxEnvironments < 1 || b.MaxEnvironments > 20 {
		return errors.New("同时环境数须在 1 到 20 之间")
	}
	if b.MaxSolvers < 1 || b.MaxSolvers > 20 {
		return errors.New("Solver 并发上限须在 1 到 20 之间")
	}
	switch b.DefaultCompletionRule {
	case "provider", "any", "all":
	default:
		return errors.New("默认完成规则须为 provider、any 或 all")
	}
	if b.DefaultHintLimit < 0 || b.DefaultHintLimit > 1000 {
		return errors.New("默认 Hint 次数上限须在 0 到 1000 之间")
	}
	if b.PollSeconds < 2 || b.PollSeconds > 3600 {
		return errors.New("快照同步间隔须在 2 到 3600 秒之间")
	}
	return nil
}

func isLoopbackURLHost(host string) bool {
	return strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1"
}

func benchmarkEndpoint(baseURL string) string {
	return "benchmark|" + strings.TrimRight(strings.TrimSpace(baseURL), "/")
}

func ReadBenchmarkToken(root, baseURL string) (string, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return "", nil
	}
	return ReadCredential(root, benchmarkCredentialID, benchmarkEndpoint(baseURL))
}

func SetBenchmarkToken(root, baseURL, token string) error {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		if strings.TrimSpace(token) != "" {
			return errors.New("请先配置评测服务地址，再保存 BENCHMARK_TOKEN")
		}
		return DeleteCredential(root, benchmarkCredentialID)
	}
	if strings.TrimSpace(token) == "" {
		return DeleteCredential(root, benchmarkCredentialID)
	}
	return SaveCredential(root, benchmarkCredentialID, benchmarkEndpoint(baseURL), strings.TrimSpace(token))
}
