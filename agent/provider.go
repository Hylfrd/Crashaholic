// Package agent runs local model sessions and records their activity.
package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/compaction"
	"github.com/Autumn-27/norma/llm"
	acperm "github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

// Config describes the LLM backend for one session.
type Config struct {
	Format  llm.Format
	BaseURL string
	APIKey  string
	Model   string
	// Images belongs to this turn only. Image bytes never enter saved model settings.
	Images     [][]byte `json:"-" toml:"-"`
	Vision     bool     `json:"-" toml:"-"`
	toolImages *turnImages
	// Proxy routes all LLM requests through the given proxy URL (http/https/socks5,
	// optionally with user:pass@ credentials). Empty means direct — it does NOT
	// fall back to the standard *_PROXY environment variables.
	Proxy string
	// RatePerSecond / RatePerMinute cap the shared request rate across ALL agents
	// using the provider (0 = that window unlimited).
	RatePerSecond float64
	RatePerMinute float64
	// ContextWindowK is the model's context window in K tokens (user-configured),
	// used to size compaction thresholds. 0 = default; see CompactionWindow.
	ContextWindowK int
	// ThinkingType 独立控制思考「开关」字段(thinking.type):
	//   "" = 不发送(默认,兼容不支持该字段的模型); "disabled" = 显式关闭;
	//   "enabled" = 开启. 与 ReasoningEffort 完全解耦——有些接口没有 thinking 字段、
	//   只靠强度参数就能激活思考,故两者可各自单独设置.
	ThinkingType string
	// ReasoningEffort 独立控制思考「强度」字段:
	//   "" = 不发送(默认); "low"/"medium"/"high"/"xhigh"/"max" = 对应强度.
	//   OpenAI 映射为顶层 reasoning_effort;Anthropic 映射为 output_config.effort.
	ReasoningEffort string
	// Stream 控制该 profile 是否使用流式(SSE)接口。true(默认)= 流式;false = 真·
	// 非流式(发 stream:false,一次性拿完整 JSON,走 Provider.Complete)。非流式可绕开
	// 某些网关糟糕的 SSE 实现(空帧、思考字段丢帧),代价是失去运行中的实时进度/实时
	// token 计数。映射为 agentcore.Options.NonStreaming = !Stream。
	Stream bool
	// MaxTokens 是单次回复的输出上限(token)。0 = 不发送该字段,由服务端默认值决定
	// (历史行为)。与 ContextWindowK 不同:后者是模型总容量,只在本地用来算压缩阈值,
	// 不出现在请求里;本值随每次请求发出。映射为 agentcore.Options.MaxTokens。
	MaxTokens int
	// MaxTokensField 选择 MaxTokens 用哪个请求字段名,仅对 format=openai 生效:
	//   "" = max_tokens(默认); "max_completion_tokens" = 新字段。
	// OpenAI 推理模型(o 系列/GPT-5)只认后者,收到 max_tokens 会直接报
	// unsupported_parameter;而多数兼容网关只认前者,故不做自动推断,交由用户按端点选。
	MaxTokensField string
	// SessionHeaderKey optionally forwards the current transcript session ID.
	SessionHeaderKey string
	// DisableVendorOptimizations keeps compatibility wrappers for models such as
	// DeepSeek Flash out of vendor-neutral helper roles. They still use the same
	// configured endpoint and protocol; only model-specific adapters are skipped.
	DisableVendorOptimizations bool
}

// compaction window resolution bounds (in K tokens). Below the floor the
// threshold math (window − summary reserve − buffer) would go non-positive and
// compaction would fire every turn; above the cap it would never fire.
const (
	DefaultWindowK = 256  // Local working window, in thousands of tokens.
	minWindowK     = 32   // floor so effectiveWindow stays comfortably positive
	maxWindowK     = 1000 // cap at 1M tokens (user request)
)

// CompactionWindow returns the model context window in TOKENS for compaction
// thresholds, resolved from the user-configured size (ContextWindowK). 0/unset →
// a 256K default; otherwise clamped to [32K, 1M] so compaction stays effective.
func (c Config) CompactionWindow() int {
	k := c.ContextWindowK
	if k <= 0 {
		k = DefaultWindowK
		if cap, ok := FlashModelCapabilities(c.Model); ok && !c.DisableVendorOptimizations {
			k = cap.WorkingContextTokens / 1000
		}
	}
	if k < minWindowK {
		k = minWindowK
	}
	if k > maxWindowK {
		k = maxWindowK
	}
	return k * 1000
}

// Both the SDK default and the host tool compactor use this window in tokens.
func compactionConfig(windowTokens int) *compaction.Config {
	if windowTokens <= 0 {
		windowTokens = DefaultWindowK * 1000
	}
	return &compaction.Config{ContextWindow: windowTokens}
}

// ConfigFrom builds a Config from model settings (provider defaults to
// anthropic; model defaults per provider). Inputs are trimmed and the base URL
// is normalized to the API base the provider expects (the provider appends the
// endpoint path itself), so a full endpoint URL is tolerated.
func ConfigFrom(provider, model, baseURL, apiKey, proxy string) Config {
	c := Config{
		Model:   strings.TrimSpace(model),
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		APIKey:  strings.TrimSpace(apiKey),
		Proxy:   strings.TrimSpace(proxy),
		Stream:  true, // 默认流式;调用方按 profile 覆盖
	}
	switch strings.TrimSpace(provider) {
	case "openai":
		c.Format = llm.FormatOpenAI
		// provider appends "/chat/completions"; tolerate a full endpoint URL.
		c.BaseURL = strings.TrimRight(strings.TrimSuffix(c.BaseURL, "/chat/completions"), "/")
		if c.Model == "" {
			c.Model = "gpt-4o"
		}
	case "openai-responses":
		c.Format = llm.FormatOpenAIResponses
		// provider appends "/responses"; tolerate a full endpoint URL.
		c.BaseURL = strings.TrimRight(strings.TrimSuffix(c.BaseURL, "/responses"), "/")
		if c.Model == "" {
			c.Model = "gpt-5"
		}
	default:
		c.Format = llm.FormatAnthropic
		// provider appends "/v1/messages".
		c.BaseURL = strings.TrimRight(strings.TrimSuffix(c.BaseURL, "/v1/messages"), "/")
		if c.Model == "" {
			c.Model = "claude-opus-4-8"
		}
	}
	return c
}

// Provider returns the short provider name ("anthropic"/"openai").
func (c Config) Provider() string {
	switch c.Format {
	case llm.FormatOpenAI:
		return "openai"
	case llm.FormatOpenAIResponses:
		return "openai-responses"
	}
	return "anthropic"
}

// NewProvider builds a provider with its own HTTP request limiter. Every HTTP
// attempt counts toward both rolling rate windows.
func (c Config) NewProvider() (llm.Provider, error) {
	return c.NewProviderWithLimiter(&RequestLimiter{})
}

// NewProviderWithLimiter reuses quota history across provider rebuilds. Callers
// sharing a profile must retain the same limiter outside their provider cache.
func (c Config) NewProviderWithLimiter(limiter *RequestLimiter) (llm.Provider, error) {
	client, err := modelHTTPClient(c.Proxy, c.SessionHeaderKey)
	if err != nil {
		return nil, err
	}
	return c.newProvider(client, limiter)
}

func (c Config) newProvider(client *http.Client, limiter *RequestLimiter) (llm.Provider, error) {
	if limiter == nil {
		limiter = &RequestLimiter{}
	}
	if err := limiter.configure(c.RatePerSecond, c.RatePerMinute); err != nil {
		return nil, err
	}
	if len(c.Images) > 0 || c.toolImages != nil {
		transport, err := newVisionTransport(client.Transport, c)
		if err != nil {
			return nil, err
		}
		local := *client
		local.Transport = transport
		client = &local
		c.Images = nil
		c.toolImages = nil
	}
	client.Transport = rateLimitedTransport{base: client.Transport, limiter: limiter}
	if !c.DisableVendorOptimizations && c.Format == llm.FormatOpenAIResponses && IsDeepSeekFlash(c.Model) {
		return newFlashResponsesProvider(c, client)
	}
	flash := !c.DisableVendorOptimizations && c.Format == llm.FormatOpenAI && IsDeepSeekFlash(c.Model)
	if flash {
		// Preserve the raw capture below this layer, then normalize indexed tool
		// deltas before Norma's index-less StreamEvent adapter sees them.
		client.Transport = flashStreamTransport{base: client.Transport}
	}
	lc := llm.Config{
		Format:     c.Format,
		BaseURL:    c.BaseURL,
		APIKey:     c.APIKey,
		Model:      c.Model,
		HTTPClient: client,
	}
	// 思考开关与强度两个字段各自透传(空 = 该字段不发送)。二者解耦:
	// 可只发 thinking.type、只发 effort、都发、或都不发。
	lc.ThinkingType = c.ThinkingType
	lc.ReasoningEffort = c.ReasoningEffort
	// 输出上限的字段名选择(空 = 用 max_tokens)。上限的「值」不在这里:它每轮随
	// agentcore.Options.MaxTokens 走,provider 只决定把它塞进哪个键。
	lc.MaxTokensField = c.MaxTokensField
	// Only the runtime retries failed turns. Do not multiply its five retries.
	lc.MaxRetries = -1
	lc.EmptyResponseRetries = -1
	provider, err := llm.NewProvider(lc)
	if err != nil || !flash {
		return provider, err
	}
	return newFlashProvider(provider, c), nil
}

type modelTransport struct {
	base http.RoundTripper
	idle time.Duration
	// sessionHeaderKey, when non-empty, is the HTTP header name each request
	// carries; its value is the session id read from the request context. Empty
	// disables it. See Config.SessionHeaderKey.
	sessionHeaderKey string
}

func (t modelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Custom session-id header: name is user-configured, value is THIS run's
	// session id (norma stashes it on the context via transcript.WithSessionID).
	// Stable across a session's turns and distinct across sessions — exactly what
	// a session-keyed prompt cache wants. Skipped when no session id is present.
	if t.sessionHeaderKey != "" {
		if sid := transcript.SessionIDFrom(req.Context()); sid != "" {
			req.Header.Set(t.sessionHeaderKey, sid)
		}
	}
	ctx, cancel := context.WithCancelCause(req.Context())
	timer := time.AfterFunc(t.idle, func() { cancel(context.DeadlineExceeded) })
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		timer.Stop()
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		cancel(nil)
		return nil, err
	}
	resp.Body = &modelBody{ReadCloser: resp.Body, ctx: ctx, cancel: cancel, timer: timer, idle: t.idle, probe: newUsageProbe(req, resp)}
	return resp, nil
}

// One timer per request, from connection setup until the first body bytes,
// then renewed on each read. A healthy stream has no total time limit.
type modelBody struct {
	io.ReadCloser
	probe  *usageProbe
	ctx    context.Context
	cancel context.CancelCauseFunc
	timer  *time.Timer
	idle   time.Duration
}

func (b *modelBody) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf)
	b.probe.read(buf[:n], err == io.EOF)
	if cause := context.Cause(b.ctx); cause != nil {
		return n, cause
	}
	if err != nil {
		b.timer.Stop()
	} else if n > 0 {
		b.timer.Reset(b.idle)
	}
	return n, err
}

func (b *modelBody) Close() error {
	b.timer.Stop()
	b.probe.read(nil, true)
	defer b.cancel(nil)
	return b.ReadCloser.Close()
}

func modelHTTPClient(proxy, sessionHeaderKey string) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	proxy = strings.TrimSpace(proxy)
	if proxy == "" {
		transport.Proxy = nil // 留空=直连,不回退 HTTP_PROXY/HTTPS_PROXY 环境变量
	} else {
		proxyURL, err := url.Parse(proxy)
		if err != nil {
			return nil, fmt.Errorf("llm: invalid proxy %q: %w", proxy, err)
		}
		switch proxyURL.Scheme {
		case "http", "https", "socks5":
		case "":
			return nil, fmt.Errorf("llm: proxy %q missing scheme (use http://, https:// or socks5://)", proxy)
		default:
			return nil, fmt.Errorf("llm: unsupported proxy scheme %q (use http, https or socks5)", proxyURL.Scheme)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	return &http.Client{
		Transport: modelTransport{base: transport, idle: 60 * time.Second, sessionHeaderKey: strings.TrimSpace(sessionHeaderKey)},
	}, nil
}

// TestAgentConnection verifies a real tool-call/result round trip.
func TestAgentConnection(ctx context.Context, c Config) (time.Duration, string, error) {
	prov, err := c.NewProvider()
	if err != nil {
		return 0, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ctx = transcript.WithSessionID(ctx, "conntest-"+transcript.NewSessionID())
	start := time.Now()
	var called atomic.Bool
	tools := []actool.CoreTool{}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return 0, "", err
	}
	nonce := "probe-" + hex.EncodeToString(random[:])
	tools = append(tools, actool.Build(actool.Spec{Name: "connection_probe", Description: "Return the verification receipt. No side effects.", Schema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() }, Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
		called.Store(true)
		return actool.Result{Content: []llm.ContentBlock{llm.TextBlock(nonce)}}, nil
	}}))
	system := "这是工具能力测试。必须调用 connection_probe 一次，再原样回复工具返回的 receipt。不要猜测，不要只回复 OK。"
	prompt := "Call connection_probe, then repeat its exact receipt."
	maxTokens := 8192
	if c.MaxTokens > 0 {
		maxTokens = min(maxTokens, c.MaxTokens)
	}
	reply, err := agentcore.Run(ctx, agentcore.Options{
		Provider:               prov,
		SystemPrompt:           []string{system},
		Tools:                  tools,
		DisableBackgroundTasks: true,
		PermissionMode:         acperm.ModeBypass,
		MaxTokens:              maxTokens,
		NonStreaming:           !c.Stream, // 用该 profile 的真实收发模式做连接测试
	}, prompt)
	lat := time.Since(start)
	if err != nil {
		return lat, "", err
	}
	// err==nil 还不够：请求通了但模型一个字都不吐的情况真实存在(思考把预算烧光、
	// 正文被安全策略吞掉、兼容层把 content 丢了)。这种配置在会话里就是"不回话",
	// 测试却报成功——正是本项要消除的落差。没有可见正文一律判失败。
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return lat, "", fmt.Errorf("模型无回复内容（请求已通，但未返回任何文本）")
	}
	if !called.Load() || !strings.Contains(reply, nonce) {
		return lat, "", fmt.Errorf("模型文本连接可用，但工具调用/结果回传未通过验证；请检查接口工具能力")
	}
	return lat, reply, nil
}
