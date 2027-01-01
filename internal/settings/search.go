package settings

import (
	"errors"
	"net/url"
	"strings"
)

const (
	DefaultDeepSeekSearchURL   = "https://api.deepseek.com"
	DefaultDeepSeekSearchCount = 6
	DefaultImageSearchCount    = 10
)

type SearchConfig struct {
	TextEnabled  bool   `toml:"text_enabled"`
	BaseURL      string `toml:"base_url"`
	APIKeyEnv    string `toml:"api_key_env,omitempty"`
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
	if s.ImageCount < 1 || s.ImageCount > 50 {
		return errors.New("DeepSeek 图片搜索结果数量须在 1 到 50 之间")
	}
	if s.APIKeyEnv != "" && !ValidEnvName(s.APIKeyEnv) {
		return errors.New("搜索密钥环境变量名无效")
	}
	return nil
}

func ReadDeepSeekSearchKey(c SearchConfig) (string, error) {
	return ReadEnvSecret(SearchKeyEnv(c))
}

func (c Config) DeepSeekSearchKey() (SecretResolution, error) {
	return ResolveSecret(c.Root, SearchKeyEnv(c.Search))
}
