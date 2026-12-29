package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/reference"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

// imageSearch exposes DeepSeek's text-to-image and image-to-image search.
// It shares the DeepSeek endpoint, API key, and content switch with web_search.
func (r *Runtime) imageSearch() tool.CoreTool {
	return ctxSpec("image_search", "调用 DeepSeek 图片搜索。只传 query 为文搜图（text_to_image）；传 image_url 或 image_base64 之一为图搜图（image_to_image），此时 query 可选作辅助文本。返回页面标题、原图/临时图片/缩略图 URL、图片说明、摘要；image_url 与 thumbnail_url 是约 7 天过期的临时链接，直接使用，不要解析或改写。content 为按顺序排列的文本/图片片段，仅在全局开启正文时返回。支持 site:、引号、排除词等查询运算符。", []field{
		{name: "query", optional: true, description: "文搜图必填：1 到 10000 字符的图片描述或检索式；图搜图可选：辅助文本查询。"},
		{name: "image_url", optional: true, description: "图搜图查询图片：HTTP(S) URL，最多 8192 字符，不能包含用户名或密码。与 image_base64 二选一。"},
		{name: "image_base64", optional: true, description: "图搜图查询图片：标准 base64（不带 data: 前缀），解码后最多 32 MiB。与 image_url 二选一。"},
		{name: "region", optional: true, description: `图搜图可选裁剪区域 JSON，例如 {"x_min":0.1,"y_min":0.2,"x_max":0.8,"y_max":0.9}；坐标相对整图、范围 0 到 1，省略为整图。`},
		{name: "ori_question", optional: true, description: "触发搜索的原始问题，可选，用于改善搜索理解。"},
	}, func(ctx context.Context, a args) (any, error) {
		o, err := r.Options()
		if err != nil {
			return nil, err
		}
		if !o.WebSearch {
			return nil, errors.New("此项目已关闭网络搜索")
		}
		cfg, err := settings.Load(r.Config.Root)
		if err != nil {
			return nil, err
		}
		if !cfg.Search.ImageEnabled {
			return nil, errors.New("DeepSeek 图片搜索已在全局设置中关闭")
		}
		key, err := settings.ReadDeepSeekSearchKey(cfg.Root, cfg.Search.BaseURL)
		if err != nil {
			return nil, err
		}
		typ := "text_to_image"
		if strings.TrimSpace(a["image_url"]) != "" || strings.TrimSpace(a["image_base64"]) != "" {
			typ = "image_to_image"
		}
		region, err := parseImageRegion(a["region"])
		if err != nil {
			return nil, err
		}
		count := cfg.Search.ImageCount
		if count <= 0 {
			count = settings.DefaultImageSearchCount
		}
		if count > 50 {
			count = 50
		}
		tr, err := cfg.Limits.Transport()
		if err != nil {
			return nil, err
		}
		defer tr.CloseIdleConnections()
		return reference.ImageSearch(ctx, reference.ImageConfig{
			Transport: tr, BaseURL: cfg.Search.BaseURL, APIKey: key,
			Count: count, NeedContent: cfg.Search.NeedContent, Type: typ,
			Query: a["query"], ImageURL: a["image_url"], ImageBase64: a["image_base64"],
			Region: region, OriginalQuestion: a["ori_question"],
		})
	})
}

func parseImageRegion(text string) (*reference.ImageRegion, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	var raw struct {
		XMin *float64 `json:"x_min"`
		YMin *float64 `json:"y_min"`
		XMax *float64 `json:"x_max"`
		YMax *float64 `json:"y_max"`
	}
	if err := decoder.Decode(&raw); err != nil {
		return nil, errors.New("region 必须是只含 x_min、y_min、x_max、y_max 的 JSON 对象")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("region 只能包含一个 JSON 对象")
	}
	region := &reference.ImageRegion{XMax: 1, YMax: 1}
	if raw.XMin != nil {
		region.XMin = *raw.XMin
	}
	if raw.YMin != nil {
		region.YMin = *raw.YMin
	}
	if raw.XMax != nil {
		region.XMax = *raw.XMax
	}
	if raw.YMax != nil {
		region.YMax = *raw.YMax
	}
	return region, nil
}
