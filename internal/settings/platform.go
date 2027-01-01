package settings

import (
	"errors"
	"sort"
	"strings"
)

const (
	AccessMCP     = "mcp"
	AccessAPI     = "api"
	AccessSDK     = "sdk"
	AccessAdapter = "adapter"
)

// APIConfig is a direct HTTP competition API profile.
type APIConfig struct {
	Endpoint string `toml:"endpoint"`
	TokenEnv string `toml:"token_env,omitempty"`
}

func (c *APIConfig) Normalize() {
	c.Endpoint = strings.TrimRight(strings.TrimSpace(c.Endpoint), "/")
}

func (c APIConfig) Validate(id string) error {
	if !contestName.MatchString(id) {
		return errors.New("比赛 API 名称只能包含字母、数字、下划线和连字符")
	}
	if !ValidContestEndpoint(c.Endpoint) {
		return errors.New("比赛 API 地址须为 HTTPS；本机测试可使用 loopback HTTP，且不得包含凭据、查询或片段")
	}
	if c.TokenEnv != "" && !ValidEnvName(c.TokenEnv) {
		return errors.New("比赛 API Token 环境变量名无效")
	}
	return nil
}

// SDKConfig drives an installed competition SDK through its Python package.
type SDKConfig struct {
	Python   string `toml:"python"`
	Endpoint string `toml:"endpoint"`
	TokenEnv string `toml:"token_env,omitempty"`
	// Deprecated: accepted only so existing sdk.toml files still load. SDK
	// constructor options now belong to the declarative platform profile.
	SkipVPNCheck bool `toml:"skip_vpn_check,omitempty"`
}

func (c *SDKConfig) Normalize() {
	c.Python = strings.TrimSpace(c.Python)
	if c.Python == "" {
		c.Python = "python3"
	}
	c.Endpoint = strings.TrimRight(strings.TrimSpace(c.Endpoint), "/")
}

func (c SDKConfig) Validate(id string) error {
	if !contestName.MatchString(id) {
		return errors.New("比赛 SDK 名称只能包含字母、数字、下划线和连字符")
	}
	if c.Python == "" || strings.ContainsAny(c.Python, "\r\n\x00") {
		return errors.New("Python 路径不能为空或包含控制字符")
	}
	if c.Endpoint != "" && !ValidContestEndpoint(c.Endpoint) {
		return errors.New("比赛平台 Base URL 须为 HTTPS；本机测试可使用 loopback HTTP，且不得包含凭据、查询或片段")
	}
	if c.TokenEnv != "" && !ValidEnvName(c.TokenEnv) {
		return errors.New("比赛 SDK Token 环境变量名无效")
	}
	return nil
}

// PlatformKey keeps MCP keys backward compatible while separating API and SDK
// profiles that may share a display name.
func PlatformKey(kind, id string) string {
	if kind == "" || kind == AccessMCP {
		return id
	}
	return kind + ":" + id
}

func SplitPlatformKey(key string) (kind, id string) {
	key = strings.TrimSpace(key)
	if prefix, rest, ok := strings.Cut(key, ":"); ok && (prefix == AccessAPI || prefix == AccessSDK || prefix == AccessAdapter) {
		return prefix, rest
	}
	return AccessMCP, key
}

func (c Config) PlatformExists(key string) bool {
	kind, id := SplitPlatformKey(key)
	switch kind {
	case AccessAPI:
		_, ok := c.APIs[id]
		return ok
	case AccessSDK:
		_, ok := c.SDKs[id]
		return ok
	default:
		_, ok := c.Servers[id]
		return ok
	}
}

func (c Config) PlatformKeys() []string {
	out := make([]string, 0, len(c.Servers)+len(c.APIs)+len(c.SDKs))
	for id := range c.Servers {
		out = append(out, id)
	}
	for id := range c.APIs {
		out = append(out, PlatformKey(AccessAPI, id))
	}
	for id := range c.SDKs {
		out = append(out, PlatformKey(AccessSDK, id))
	}
	sort.Strings(out)
	return out
}

func PlatformLabel(key string) string {
	if key == "" {
		return "未设置"
	}
	kind, id := SplitPlatformKey(key)
	return strings.ToUpper(kind) + " · " + id
}

// ResolvedPlatform is the runtime-facing configuration for API and SDK
// adapters. MCP continues to resolve its token through Config.OpenContest.
type ResolvedPlatform struct {
	Kind, ID, Endpoint, Python string
	Token                      string
}

func (c Config) ResolvePlatform(key string) (ResolvedPlatform, error) {
	kind, id := SplitPlatformKey(key)
	switch kind {
	case AccessAPI:
		profile, ok := c.APIs[id]
		if !ok {
			return ResolvedPlatform{}, errors.New("未配置比赛 API")
		}
		resolution, err := ResolveSecret(c.Root, profile.EffectiveTokenEnv(id))
		if err != nil {
			return ResolvedPlatform{}, err
		}
		return ResolvedPlatform{Kind: kind, ID: id, Endpoint: profile.Endpoint, Token: resolution.Value}, nil
	case AccessSDK:
		profile, ok := c.SDKs[id]
		if !ok {
			return ResolvedPlatform{}, errors.New("未配置比赛 SDK")
		}
		resolution, err := ResolveSecret(c.Root, profile.EffectiveTokenEnv(id))
		if err != nil {
			return ResolvedPlatform{}, err
		}
		return ResolvedPlatform{Kind: kind, ID: id, Endpoint: profile.Endpoint, Python: profile.Python, Token: resolution.Value}, nil
	default:
		return ResolvedPlatform{}, errors.New("该接入方式不是比赛 API 或 SDK")
	}
}
