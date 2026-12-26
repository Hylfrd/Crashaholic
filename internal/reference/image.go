package reference

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

const (
	defaultImageCount   = 10
	maxImageBase64Bytes = 32 << 20
	maxImageURLLength   = 8192
)

// ImageRegion selects the part of a query image used by image_to_image search.
// Coordinates are relative to the whole image and range from 0 to 1.
type ImageRegion struct {
	XMin float64 `json:"x_min"`
	YMin float64 `json:"y_min"`
	XMax float64 `json:"x_max"`
	YMax float64 `json:"y_max"`
}

type ImageConfig struct {
	Transport        http.RoundTripper
	BaseURL          string
	APIKey           string
	Count            int
	NeedContent      bool
	Type             string // text_to_image or image_to_image
	Query            string
	ImageURL         string
	ImageBase64      string
	Region           *ImageRegion
	OriginalQuestion string
}

type ImageContentPart struct {
	Type   string `json:"type"`
	Text   string `json:"text,omitempty"`
	ImgURL string `json:"img_url,omitempty"`
	ImgAlt string `json:"img_alt,omitempty"`
}

type ImageResult struct {
	Title        string             `json:"title"`
	PageURL      string             `json:"page_url"`
	ImageURL     string             `json:"image_url,omitempty"`
	OriginURL    string             `json:"origin_url,omitempty"`
	ThumbnailURL string             `json:"thumbnail_url,omitempty"`
	ImageAlt     string             `json:"image_alt,omitempty"`
	Snippet      string             `json:"snippet,omitempty"`
	Summary      string             `json:"summary,omitempty"`
	Content      []ImageContentPart `json:"content,omitempty"`
	Source       string             `json:"source,omitempty"`
	SiteIcon     string             `json:"site_icon,omitempty"`
	Published    string             `json:"published_at,omitempty"`
	Score        float64            `json:"score,omitempty"`
	Authority    int                `json:"authority,omitempty"`
}

type ImageResponse struct {
	Provider string        `json:"provider"`
	Type     string        `json:"type"`
	Query    string        `json:"query,omitempty"`
	Items    []ImageResult `json:"items"`
}

func ImageSearch(ctx context.Context, cfg ImageConfig) (ImageResponse, error) {
	return newBackend(Config{}, cfg.Transport).imageSearch(ctx, cfg)
}

func normalizeImageRequest(cfg ImageConfig) (string, map[string]any, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return "", nil, errors.New("请先在 设置 → 搜索 中配置 DeepSeek API Key")
	}
	typ := strings.TrimSpace(cfg.Type)
	if typ == "" {
		typ = "text_to_image"
	}
	if typ != "text_to_image" && typ != "image_to_image" {
		return "", nil, errors.New("DeepSeek 图片搜索类型必须是 text_to_image 或 image_to_image")
	}
	count := cfg.Count
	if count == 0 {
		count = defaultImageCount
	}
	if count < 1 || count > 50 {
		return "", nil, errors.New("DeepSeek 图片搜索结果数量须在 1 到 50 之间")
	}
	if utf8.RuneCountInString(cfg.OriginalQuestion) > 10000 {
		return "", nil, errors.New("原始问题不能超过 10000 个 Unicode 字符")
	}
	query := strings.TrimSpace(cfg.Query)
	body := map[string]any{"type": typ, "count": count, "need_content": cfg.NeedContent}
	if cfg.Query != "" && query == "" {
		return "", nil, errors.New("图片搜索词不能全部为空白")
	}
	if query != "" {
		if !utf8.ValidString(cfg.Query) || utf8.RuneCountInString(query) > 10000 {
			return "", nil, errors.New("图片搜索词必须包含 1 到 10000 个 Unicode 字符")
		}
		body["query"] = cfg.Query
	}
	if strings.TrimSpace(cfg.OriginalQuestion) != "" {
		body["ori_question"] = cfg.OriginalQuestion
	}
	imageURL := strings.TrimSpace(cfg.ImageURL)
	imageBase64 := strings.TrimSpace(cfg.ImageBase64)
	switch typ {
	case "text_to_image":
		if query == "" {
			return "", nil, errors.New("文搜图必须提供图片搜索词 query")
		}
		if imageURL != "" || imageBase64 != "" {
			return "", nil, errors.New("text_to_image 不接受查询图片；图搜图请使用 type=image_to_image")
		}
		if cfg.Region != nil {
			return "", nil, errors.New("image region 仅可用于 image_to_image")
		}
	case "image_to_image":
		if (imageURL == "") == (imageBase64 == "") {
			return "", nil, errors.New("图搜图必须在 image_url 和 image_base64 中恰好提供一个")
		}
		image := map[string]any{}
		if imageURL != "" {
			if len(imageURL) > maxImageURLLength {
				return "", nil, errors.New("查询图片 URL 不能超过 8192 个字符")
			}
			u, err := url.Parse(imageURL)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
				return "", nil, errors.New("查询图片 URL 必须是带主机名的 HTTP(S) 地址，且不能包含用户名或密码")
			}
			image["url"] = imageURL
		} else {
			if strings.HasPrefix(strings.ToLower(imageBase64), "data:") {
				return "", nil, errors.New("image_base64 必须是标准 base64，不能带 data: 前缀")
			}
			if len(imageBase64) > base64.StdEncoding.EncodedLen(maxImageBase64Bytes)+4 {
				return "", nil, errors.New("查询图片解码后不能超过 32 MiB")
			}
			decoded, err := base64.StdEncoding.DecodeString(imageBase64)
			if err != nil || len(decoded) == 0 {
				return "", nil, errors.New("image_base64 不是有效的标准 base64 图片")
			}
			if len(decoded) > maxImageBase64Bytes {
				return "", nil, errors.New("查询图片解码后不能超过 32 MiB")
			}
			image["base64"] = imageBase64
		}
		if cfg.Region != nil {
			region := *cfg.Region
			if region.XMax == 0 && region.YMax == 0 {
				region.XMax, region.YMax = 1, 1
			}
			valid := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1 }
			if !valid(region.XMin) || !valid(region.YMin) || !valid(region.XMax) || !valid(region.YMax) || region.XMax <= region.XMin || region.YMax <= region.YMin {
				return "", nil, errors.New("image region 必须在 0 到 1 之间，且 x_max>x_min、y_max>y_min")
			}
			image["region"] = map[string]float64{
				"x_min": region.XMin, "y_min": region.YMin, "x_max": region.XMax, "y_max": region.YMax,
			}
		}
		body["image"] = image
	}
	return typ, body, nil
}

func (b *backend) imageSearch(ctx context.Context, cfg ImageConfig) (ImageResponse, error) {
	typ, body, err := normalizeImageRequest(cfg)
	if err != nil {
		return ImageResponse{}, err
	}
	link, err := endpoint(cfg.BaseURL)
	if err != nil {
		return ImageResponse{}, err
	}
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, link, bytes.NewReader(data))
	if err != nil {
		return ImageResponse{}, errors.New("无法创建 DeepSeek 图片搜索请求")
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.APIKey))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := b.client.Do(req)
	if err != nil {
		return ImageResponse{}, errors.New("DeepSeek 图片搜索请求失败，请检查网络或代理")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return ImageResponse{}, errors.New("DeepSeek 图片搜索响应过大或读取中断")
	}
	if res.StatusCode != http.StatusOK {
		return ImageResponse{}, imageStatusError(res.StatusCode)
	}
	var payload struct {
		Type    string `json:"type"`
		Results []struct {
			Image struct {
				OriginURL    string  `json:"originurl"`
				ImageAlt     string  `json:"image_alt"`
				URL          *string `json:"url"`
				ThumbnailURL *string `json:"thumbnail_url"`
			} `json:"image"`
			RerankScore float64 `json:"rerank_score"`
			Title       string  `json:"title"`
			URL         string  `json:"url"`
			Snippet     string  `json:"snippet"`
			Summary     string  `json:"summary"`
			Content     []struct {
				Type   string `json:"type"`
				Text   string `json:"text"`
				ImgURL string `json:"img_url"`
				ImgAlt string `json:"img_alt"`
			} `json:"content"`
			SiteName  string `json:"site_name"`
			SiteIcon  string `json:"site_icon"`
			Date      string `json:"date"`
			Authority int    `json:"authority"`
		} `json:"results"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return ImageResponse{}, errors.New("DeepSeek 图片搜索返回了无法解析的数据")
	}
	items := make([]ImageResult, 0, len(payload.Results))
	for _, v := range payload.Results {
		item := ImageResult{
			Title: clean(v.Title, 500), PageURL: clean(v.URL, 2048),
			OriginURL: clean(v.Image.OriginURL, 2048), ImageAlt: clean(v.Image.ImageAlt, 500),
			Snippet: clean(v.Snippet, 500), Summary: clean(v.Summary, 2000),
			Source: clean(v.SiteName, 200), SiteIcon: clean(v.SiteIcon, 2048),
			Published: clean(v.Date, 80), Score: v.RerankScore, Authority: v.Authority,
		}
		if v.Image.URL != nil {
			item.ImageURL = clean(*v.Image.URL, 4096)
		}
		if v.Image.ThumbnailURL != nil {
			item.ThumbnailURL = clean(*v.Image.ThumbnailURL, 4096)
		}
		for _, c := range v.Content {
			switch c.Type {
			case "text":
				if text := clean(c.Text, 5000); text != "" {
					item.Content = append(item.Content, ImageContentPart{Type: "text", Text: text})
				}
			case "image":
				part := ImageContentPart{Type: "image", ImgURL: clean(c.ImgURL, 2048), ImgAlt: clean(c.ImgAlt, 500)}
				if part.ImgURL != "" || part.ImgAlt != "" {
					item.Content = append(item.Content, part)
				}
			}
		}
		items = append(items, item)
	}
	if payload.Type == "" {
		payload.Type = typ
	}
	return ImageResponse{Provider: "DeepSeek Image Search", Type: payload.Type, Query: cfg.Query, Items: items}, nil
}

func imageStatusError(code int) error {
	switch code {
	case http.StatusBadRequest:
		return errors.New("DeepSeek 图片搜索请求参数无效，或查询图片不可用/未通过内容检查")
	case http.StatusUnauthorized:
		return errors.New("DeepSeek 图片搜索 API Key 无效，请在 设置 → 搜索 中重新填写")
	case http.StatusPaymentRequired:
		return errors.New("DeepSeek 账户余额不足，图片搜索请求未执行")
	case http.StatusRequestTimeout:
		return errors.New("DeepSeek 图片搜索读取请求体超时，请重试")
	case http.StatusRequestEntityTooLarge:
		return errors.New("DeepSeek 图片搜索请求体超过 48 MiB")
	case http.StatusTooManyRequests:
		return errors.New("DeepSeek 图片搜索 QPS 超限，请稍后重试")
	case http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return fmt.Errorf("DeepSeek 图片搜索服务暂时不可用（HTTP %d），请稍后重试", code)
	default:
		return fmt.Errorf("DeepSeek 图片搜索返回 HTTP %d", code)
	}
}
