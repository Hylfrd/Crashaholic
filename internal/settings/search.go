package settings

import (
	"errors"
	"net/url"
	"strings"
)

const (
	DefaultDeepSeekSearchURL   = "https://api.deepseek.com"
	DefaultDeepSeekSearchCount = 6
	DefaultImageSearchCount    = 20
	deepSeekSearchCredential   = "deepseek-search"
	braveImageSearchCredential = "brave-image-search"
)

type SearchConfig struct {
	TextEnabled  bool   `toml:"text_enabled"`
	BaseURL      string `toml:"base_url"`
	Count        int    `toml:"count"`
	NeedContent  bool   `toml:"need_content"`
	ImageEnabled bool   `toml:"image_enabled"`
	ImageCount   int    `toml:"image_count"`
}

func DefaultSearchConfig() SearchConfig {
	return SearchConfig{TextEnabled: true, BaseURL: DefaultDeepSeekSearchURL, Count: DefaultDeepSeekSearchCount, ImageEnabled: false, ImageCount: DefaultImageSearchCount}
}

func (s SearchConfig) Validate() error {
	u, err := url.Parse(strings.TrimSpace(s.BaseURL))
	if err != nil || u.Host == "" || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("DeepSeek 搜索地址须为 HTTPS 服务根地址，例如 https://api.deepseek.com")
	}
	if s.Count < 1 || s.Count > 50 {
		return errors.New("DeepSeek 搜索结果数量须在 1 到 50 之间")
	}
	if s.ImageCount < 1 || s.ImageCount > 200 {
		return errors.New("图片搜索结果数量须在 1 到 200 之间")
	}
	return nil
}

func normalizedSearchURL(raw string) string {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		raw = DefaultDeepSeekSearchURL
	}
	return raw
}

func deepSeekSearchEndpoint(base string) string {
	return "search|" + normalizedSearchURL(base)
}

func ReadDeepSeekSearchKey(root, base string) (string, error) {
	return ReadCredential(root, deepSeekSearchCredential, deepSeekSearchEndpoint(base))
}

func SetDeepSeekSearchKey(root, base, key string) error {
	if strings.TrimSpace(key) == "" {
		return DeleteCredential(root, deepSeekSearchCredential)
	}
	return SaveCredential(root, deepSeekSearchCredential, deepSeekSearchEndpoint(base), strings.TrimSpace(key))
}

func ReadBraveImageSearchKey(root string) (string, error) {
	return ReadCredential(root, braveImageSearchCredential, "images|https://api.search.brave.com")
}

func SetBraveImageSearchKey(root, key string) error {
	if strings.TrimSpace(key) == "" {
		return DeleteCredential(root, braveImageSearchCredential)
	}
	return SaveCredential(root, braveImageSearchCredential, "images|https://api.search.brave.com", strings.TrimSpace(key))
}
