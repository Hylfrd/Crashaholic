package reference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

const (
	braveImageEndpoint = "https://api.search.brave.com/res/v1/images/search"
	maxImageResponse   = 8 << 20
)

type ImageConfig struct {
	Transport http.RoundTripper
	APIKey    string
	Count     int
}

type ImageResult struct {
	Title       string `json:"title"`
	PageURL     string `json:"page_url"`
	ImageURL    string `json:"image_url"`
	Thumbnail   string `json:"thumbnail"`
	Source      string `json:"source,omitempty"`
	PageFetched string `json:"page_fetched,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	Confidence  string `json:"confidence,omitempty"`
}

type ImageResponse struct {
	Provider string        `json:"provider"`
	Query    string        `json:"query"`
	Items    []ImageResult `json:"items"`
}

func ImageSearch(ctx context.Context, cfg ImageConfig, query string) (ImageResponse, error) {
	return newBackend(Config{}, cfg.Transport).imageSearch(ctx, cfg, query)
}

func (b *backend) imageSearch(ctx context.Context, cfg ImageConfig, query string) (ImageResponse, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return ImageResponse{}, errors.New("请先在 设置 → 搜索 中配置 Brave 图片搜索 API Key")
	}
	if strings.TrimSpace(query) == "" || !utf8.ValidString(query) || utf8.RuneCountInString(query) > 400 {
		return ImageResponse{}, errors.New("图片搜索词必须包含 1 到 400 个字符")
	}
	count := cfg.Count
	if count == 0 {
		count = 20
	}
	if count < 1 || count > 200 {
		return ImageResponse{}, errors.New("图片搜索结果数量须在 1 到 200 之间")
	}
	values := url.Values{
		"q": {query}, "count": {fmt.Sprint(count)}, "country": {"ALL"},
		"safesearch": {"off"}, "spellcheck": {"false"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, braveImageEndpoint+"?"+values.Encode(), nil)
	if err != nil {
		return ImageResponse{}, errors.New("无法创建图片搜索请求")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", strings.TrimSpace(cfg.APIKey))
	res, err := b.client.Do(req)
	if err != nil {
		return ImageResponse{}, errors.New("Brave 图片搜索请求失败，请检查网络或代理")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxImageResponse+1))
	if err != nil || len(raw) > maxImageResponse {
		return ImageResponse{}, errors.New("Brave 图片搜索响应过大或读取中断")
	}
	if res.StatusCode != http.StatusOK {
		return ImageResponse{}, imageStatusError(res.StatusCode)
	}
	var payload struct {
		Results []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Source      string `json:"source"`
			PageFetched string `json:"page_fetched"`
			Confidence  string `json:"confidence"`
			Thumbnail   struct {
				Src string `json:"src"`
			} `json:"thumbnail"`
			Properties struct {
				URL    string `json:"url"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
			} `json:"properties"`
		} `json:"results"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return ImageResponse{}, errors.New("Brave 图片搜索返回了无法解析的数据")
	}
	items := make([]ImageResult, 0, len(payload.Results))
	for _, v := range payload.Results {
		items = append(items, ImageResult{
			Title: clean(v.Title, 500), PageURL: v.URL, ImageURL: v.Properties.URL,
			Thumbnail: v.Thumbnail.Src, Source: clean(v.Source, 200),
			PageFetched: clean(v.PageFetched, 80), Width: v.Properties.Width, Height: v.Properties.Height,
			Confidence: clean(v.Confidence, 40),
		})
	}
	return ImageResponse{Provider: "Brave Image Search", Query: query, Items: items}, nil
}

func imageStatusError(code int) error {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return errors.New("Brave 图片搜索 API Key 无效或当前套餐未包含 Image Search")
	case http.StatusBadRequest:
		return errors.New("Brave 图片搜索请求参数无效或套餐未包含 Image Search")
	case http.StatusTooManyRequests:
		return errors.New("Brave 图片搜索 QPS 超限，请稍后重试")
	default:
		return fmt.Errorf("Brave 图片搜索返回 HTTP %d", code)
	}
}
