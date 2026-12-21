package settings

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/Autumn-27/artex/agent"
)

// Provider is a reusable endpoint. Key is an environment variable name only.
type Provider struct {
	Label    string `toml:"label"`
	Protocol string `toml:"protocol"`
	BaseURL  string `toml:"base_url"`
	Key      string `toml:"key_env"`
	Proxy    string `toml:"proxy,omitempty"`
}

var providerIDPattern = regexp.MustCompile("^[a-z][a-z0-9_-]{0,63}$")
var keyPattern = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")

func Presets() map[string]Provider {
	return map[string]Provider{
		"deepseek":  {Label: "DeepSeek", Protocol: "openai", BaseURL: "https://api.deepseek.com", Key: "DEEPSEEK_API_KEY"},
		"openai":    {Label: "OpenAI", Protocol: "openai-responses", BaseURL: "https://api.openai.com/v1", Key: "OPENAI_API_KEY"},
		"anthropic": {Label: "Anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", Key: "ANTHROPIC_API_KEY"},
		"kimi":      {Label: "Kimi", Protocol: "openai", BaseURL: "https://api.moonshot.ai/v1", Key: "MOONSHOT_API_KEY"},
	}
}

func (p Provider) Validate(id string) error {
	if !providerIDPattern.MatchString(id) {
		return errors.New("提供商 ID 须以小写字母开头，限小写字母、数字、_、-，最长 64 位")
	}
	if p.Protocol != "openai" && p.Protocol != "openai-responses" && p.Protocol != "anthropic" {
		return errors.New("不支持的 API 协议")
	}
	u, e := url.Parse(p.BaseURL)
	if e != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return errors.New("请填写不含凭据、参数或片段的 HTTP(S) API 地址")
	}
	if p.Key != "" && !keyPattern.MatchString(p.Key) {
		return errors.New("请填写环境变量名称")
	}
	if p.Proxy != "" {
		u, e := url.Parse(p.Proxy)
		if e != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
			return errors.New("代理地址应为 HTTP、HTTPS 或 SOCKS5 地址，不含账号密码")
		}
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

// Resolve secrets only when a provider is used. Neither TOML nor a settings
// snapshot contains a saved API key.
func (c Config) ProviderKey(id string) (string, error) {
	p, ok := c.Providers[id]
	if !ok {
		return "", errors.New("提供商不存在")
	}
	if e := p.Validate(id); e != nil {
		return "", e
	}
	key, e := ReadCredential(c.Root, id, p.Endpoint())
	if e != nil || key != "" {
		return key, e
	}
	if p.Key != "" {
		key = strings.TrimSpace(os.Getenv(p.Key))
		if key == "" {
			return "", fmt.Errorf("请填写 API 密钥或设置 %s", p.Key)
		}
	}
	return key, nil
}

func (c Config) Profile(id string) (agent.Config, error) {
	m, ok := c.Models[id]
	if !ok || strings.TrimSpace(m.Name) == "" {
		return agent.Config{}, fmt.Errorf("请先在设置中配置模型 %s", id)
	}
	key := ""
	if m.ProviderID != "" {
		p := c.Providers[m.ProviderID]
		var err error
		key, err = c.ProviderKey(m.ProviderID)
		if err != nil {
			return agent.Config{}, err
		}
		if m.Protocol != "" {
			switch m.Protocol {
			case "openai", "openai-responses", "anthropic":
			default:
				return agent.Config{}, errors.New("不支持的模型协议")
			}
			p.Protocol = m.Protocol
		}
		m.Provider = p.Protocol
		m.BaseURL = p.base()
	} else {
		if m.Provider != "openai" && m.Provider != "openai-responses" && m.Provider != "anthropic" {
			return agent.Config{}, errors.New("unsupported model provider")
		}
		if m.Key != "" {
			key = os.Getenv(m.Key)
			if key == "" {
				return agent.Config{}, fmt.Errorf("模型缺少环境变量 %s", m.Key)
			}
		}
	}
	if key == "" {
		key = "local-no-auth"
	}
	cfg := agent.ConfigFrom(m.Provider, m.Name, m.BaseURL, key, "")
	if m.ProviderID != "" {
		cfg.Proxy = c.Providers[m.ProviderID].Proxy
	}

	cfg.Stream = m.Stream
	cfg.ContextWindowK = m.Window
	cfg.MaxTokens = m.MaxTokens
	return cfg, nil
}
