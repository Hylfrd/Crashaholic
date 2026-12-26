// Package reference retrieves search results and web documents.
package reference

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
	"unicode/utf8"
)

const (
	defaultBaseURL = "https://api.deepseek.com"
	defaultCount   = 6
	maxResponse    = 16 << 20
)

type Config struct {
	Transport   http.RoundTripper
	BaseURL     string
	APIKey      string
	Count       int
	NeedContent bool
}

type Result struct {
	Title     string  `json:"title"`
	URL       string  `json:"url"`
	Snippet   string  `json:"snippet"`
	Summary   string  `json:"summary,omitempty"`
	Content   string  `json:"content,omitempty"`
	Source    string  `json:"source,omitempty"`
	Published string  `json:"published_at,omitempty"`
	Score     float64 `json:"score,omitempty"`
	Authority int     `json:"authority,omitempty"`
}

type Response struct {
	Provider string   `json:"provider"`
	Query    string   `json:"query"`
	Items    []Result `json:"items"`
}

type backend struct {
	cfg    Config
	client *http.Client
}

func newBackend(cfg Config, transport http.RoundTripper) *backend {
	return &backend{
		cfg: cfg,
		client: &http.Client{
			Transport: transport,
			Timeout:   60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func Search(ctx context.Context, cfg Config, query, originalQuestion string) (Response, error) {
	return newBackend(cfg, cfg.Transport).search(ctx, query, originalQuestion)
}

func endpoint(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		raw = defaultBaseURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(raw, "/v1/tools/search") {
		return "", errors.New("DeepSeek 搜索地址须为 HTTPS 服务根地址，例如 https://api.deepseek.com")
	}
	return raw + "/v1/tools/search", nil
}

func (b *backend) search(ctx context.Context, query, originalQuestion string) (Response, error) {
	if strings.TrimSpace(b.cfg.APIKey) == "" {
		return Response{}, errors.New("请先在 设置 → 搜索 中配置 DeepSeek API Key")
	}
	if !utf8.ValidString(query) || utf8.RuneCountInString(strings.TrimSpace(query)) < 1 || utf8.RuneCountInString(query) > 10000 {
		return Response{}, errors.New("搜索词必须包含 1 到 10000 个 Unicode 字符")
	}
	if utf8.RuneCountInString(originalQuestion) > 10000 {
		return Response{}, errors.New("原始问题不能超过 10000 个 Unicode 字符")
	}
	count := b.cfg.Count
	if count == 0 {
		count = defaultCount
	}
	if count < 1 || count > 50 {
		return Response{}, errors.New("DeepSeek 搜索结果数量须在 1 到 50 之间")
	}
	link, err := endpoint(b.cfg.BaseURL)
	if err != nil {
		return Response{}, err
	}
	body := map[string]any{"query": query, "count": count, "need_content": b.cfg.NeedContent}
	if strings.TrimSpace(originalQuestion) != "" {
		body["ori_question"] = originalQuestion
	}
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, link, bytes.NewReader(data))
	if err != nil {
		return Response{}, errors.New("无法创建 DeepSeek 搜索请求")
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(b.cfg.APIKey))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := b.client.Do(req)
	if err != nil {
		return Response{}, errors.New("DeepSeek 搜索请求失败，请检查网络或代理")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return Response{}, errors.New("DeepSeek 搜索响应过大或读取中断")
	}
	if res.StatusCode != http.StatusOK {
		return Response{}, deepSeekStatusError(res.StatusCode)
	}
	var payload struct {
		Results []struct {
			RerankScore float64 `json:"rerank_score"`
			Title       string  `json:"title"`
			URL         string  `json:"url"`
			Snippet     string  `json:"snippet"`
			Summary     string  `json:"summary"`
			Content     string  `json:"content"`
			SiteName    string  `json:"site_name"`
			Date        string  `json:"date"`
			Authority   int     `json:"authority"`
		} `json:"results"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return Response{}, errors.New("DeepSeek 搜索返回了无法解析的数据")
	}
	items := make([]Result, 0, len(payload.Results))
	for _, v := range payload.Results {
		items = append(items, Result{
			Title: clean(v.Title, 120), URL: clean(v.URL, 512), Snippet: clean(v.Snippet, 250),
			Summary: clean(v.Summary, 500), Content: clean(v.Content, 8000),
			Source: clean(v.SiteName, 100), Published: clean(v.Date, 80),
			Score: v.RerankScore, Authority: v.Authority,
		})
	}
	return Response{Provider: "DeepSeek Search", Query: query, Items: items}, nil
}

func deepSeekStatusError(code int) error {
	switch code {
	case http.StatusUnauthorized:
		return errors.New("DeepSeek 搜索 API Key 无效，请在 设置 → 搜索 中重新填写")
	case http.StatusPaymentRequired:
		return errors.New("DeepSeek 账户余额不足，搜索请求未执行")
	case http.StatusRequestTimeout:
		return errors.New("DeepSeek 搜索读取请求超时，请重试")
	case http.StatusRequestEntityTooLarge:
		return errors.New("DeepSeek 搜索请求体过大")
	case http.StatusTooManyRequests:
		return errors.New("DeepSeek 搜索 QPS 超限，请稍后重试")
	case http.StatusBadRequest:
		return errors.New("DeepSeek 搜索请求参数无效")
	case http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return fmt.Errorf("DeepSeek 搜索服务暂时不可用（HTTP %d）", code)
	default:
		return fmt.Errorf("DeepSeek 搜索返回 HTTP %d", code)
	}
}

func clean(value string, maxRunes int) string {
	value = strings.Join(strings.Fields(value), " ")
	if utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	runes := []rune(value)
	return string(runes[:maxRunes-1]) + "…"
}
