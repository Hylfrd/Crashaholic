package settings

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/Hylfrd/Crashaholic/agent"
)

type Provider struct {
	Label      string `toml:"label,omitempty"`
	Protocol   string `toml:"protocol"`
	BaseURL    string `toml:"base_url,omitempty"`
	BaseURLEnv string `toml:"base_url_env,omitempty"`
	APIKey     string `json:"-" toml:"api_key,omitempty"`
	APIKeyEnv  string `toml:"api_key_env,omitempty"`
}

var providerIDPattern = regexp.MustCompile("^[a-z][a-z0-9_-]{0,63}$")

func Presets() map[string]Provider {
	return map[string]Provider{
		"deepseek":  {Label: "DeepSeek", Protocol: "openai", BaseURL: "https://api.deepseek.com"},
		"openai":    {Label: "OpenAI", Protocol: "openai-responses", BaseURL: "https://api.openai.com/v1"},
		"anthropic": {Label: "Anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com"},
		"kimi":      {Label: "Kimi", Protocol: "openai", BaseURL: "https://api.moonshot.ai/v1"},
	}
}

func (p Provider) Validate(id string) error {
	if err := p.validateIdentity(id); err != nil {
		return err
	}
	if p.APIKey != "" {
		if normalized, err := normalizeSecret("API Key", p.APIKey); err != nil || normalized == "" {
			return errors.New("本地 API Key 格式无效")
		}
	}
	if p.BaseURL != "" {
		return validateProviderBaseURL(p.BaseURL)
	}
	return nil
}

func (p Provider) validateIdentity(id string) error {
	if !providerIDPattern.MatchString(id) {
		return errors.New("提供商 ID 须以小写字母开头，限小写字母、数字、_、-，最长 64 位")
	}
	if p.Protocol != "openai" && p.Protocol != "openai-responses" && p.Protocol != "anthropic" {
		return errors.New("不支持的 API 协议")
	}
	if p.BaseURLEnv != "" && !ValidEnvName(p.BaseURLEnv) {
		return errors.New("地址环境变量名无效")
	}
	if p.APIKeyEnv != "" && !ValidEnvName(p.APIKeyEnv) {
		return errors.New("密钥环境变量名无效")
	}
	return nil
}

func validateProviderBaseURL(raw string) error {
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return errors.New("请填写不含凭据、参数或片段的 HTTP(S) API 地址")
	}
	return nil
}

func (p Provider) base() string {
	base := agent.ConfigFrom(p.Protocol, "", p.BaseURL, "", "").BaseURL
	if p.Protocol == "anthropic" {
		base = strings.TrimSuffix(base, "/v1")
	}
	return base
}
func (p Provider) Endpoint() string { return p.Protocol + "|" + p.base() }

func (c Config) ProviderBaseURL(id string) (SecretResolution, error) {
	p, ok := c.Providers[id]
	if !ok {
		return SecretResolution{}, errors.New("提供商不存在")
	}
	if e := p.validateIdentity(id); e != nil {
		return SecretResolution{}, e
	}
	resolved, err := ResolveConfigValue(ProviderBaseURLEnv(p, id), p.BaseURL)
	if err != nil {
		return SecretResolution{}, err
	}
	if resolved.Value == "" {
		return SecretResolution{}, errors.New("尚未配置提供商 API 地址")
	}
	if err := validateProviderBaseURL(resolved.Value); err != nil {
		return SecretResolution{}, err
	}
	return resolved, nil
}

func (c Config) ProviderKeyResolution(id string) (SecretResolution, error) {
	p, ok := c.Providers[id]
	if !ok {
		return SecretResolution{}, errors.New("提供商不存在")
	}
	if e := p.validateIdentity(id); e != nil {
		return SecretResolution{}, e
	}
	return ResolveConfiguredSecret(c.Root, ProviderKeyEnv(p, id), p.APIKey)
}

func (c Config) ProviderKey(id string) (string, error) {
	resolution, err := c.ProviderKeyResolution(id)
	return resolution.Value, err
}

func (c Config) Profile(id string) (agent.Config, error) {
	m, ok := c.Models[id]
	if !ok || strings.TrimSpace(m.Name) == "" {
		return agent.Config{}, fmt.Errorf("请先在设置中配置模型 %s", id)
	}
	p := c.Providers[m.ProviderID]
	baseURL, err := c.ProviderBaseURL(m.ProviderID)
	if err != nil {
		return agent.Config{}, err
	}
	p.BaseURL = baseURL.Value
	key, err := c.ProviderKey(m.ProviderID)
	if err != nil {
		return agent.Config{}, err
	}
	if m.Protocol != "" {
		p.Protocol = m.Protocol
		if err := p.Validate(m.ProviderID); err != nil {
			return agent.Config{}, err
		}
	}
	if key == "" {
		key = "local-no-auth"
	}
	cfg := agent.ConfigFrom(p.Protocol, m.Name, p.base(), key, c.Limits.Proxy)
	cfg.Vision = m.Vision
	cfg.ThinkingType = "enabled"
	cfg.Stream = m.Stream
	cfg.ContextWindowK = m.Window
	cfg.MaxTokens = m.MaxTokens
	return cfg, nil
}
