package settings

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const (
	AccessMCP = "mcp"
	AccessAPI = "api"
	AccessSDK = "sdk"
)

// APIConfig is a direct HTTP competition API profile.
type APIConfig struct {
	Endpoint string `toml:"endpoint"`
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
	return nil
}

// SDKConfig drives an installed competition SDK through its Python package.
type SDKConfig struct {
	Python       string `toml:"python"`
	Endpoint     string `toml:"endpoint"`
	SkipVPNCheck bool   `toml:"skip_vpn_check,omitempty"`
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
	if !ValidContestEndpoint(c.Endpoint) {
		return errors.New("比赛 SDK 地址须为 HTTPS；本机测试可使用 loopback HTTP，且不得包含凭据、查询或片段")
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
	if prefix, rest, ok := strings.Cut(key, ":"); ok && (prefix == AccessAPI || prefix == AccessSDK) {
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
// adapters. MCP continues to use Config.OpenContest and its OAuth flow.
type ResolvedPlatform struct {
	Kind, ID, Endpoint, Python string
	SkipVPNCheck               bool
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
		token, err := c.platformToken(key, profile.Endpoint)
		if err != nil {
			return ResolvedPlatform{}, err
		}
		return ResolvedPlatform{Kind: kind, ID: id, Endpoint: profile.Endpoint, Token: token}, nil
	case AccessSDK:
		profile, ok := c.SDKs[id]
		if !ok {
			return ResolvedPlatform{}, errors.New("未配置比赛 SDK")
		}
		token, err := c.platformToken(key, profile.Endpoint)
		if err != nil {
			return ResolvedPlatform{}, err
		}
		return ResolvedPlatform{Kind: kind, ID: id, Endpoint: profile.Endpoint, Python: profile.Python,
			SkipVPNCheck: profile.SkipVPNCheck, Token: token}, nil
	default:
		return ResolvedPlatform{}, errors.New("该接入方式不是比赛 API 或 SDK")
	}
}

func platformCredentialID(kind, id string) string {
	raw := kind + "-" + id
	if credentialID.MatchString(raw) {
		return raw
	}
	sum := sha256.Sum256([]byte(kind + "\x00" + id))
	return fmt.Sprintf("%s-%x", kind, sum[:20])
}

func platformCredentialEndpoint(kind, endpoint string) string {
	return kind + "|" + strings.TrimRight(strings.TrimSpace(endpoint), "/")
}

func (c Config) PlatformAuthMethod(key string) (string, error) {
	kind, id := SplitPlatformKey(key)
	var endpoint string
	switch kind {
	case AccessAPI:
		profile, ok := c.APIs[id]
		if !ok || profile.Endpoint == "" {
			return "", errors.New("请先设置比赛 API 地址")
		}
		endpoint = profile.Endpoint
	case AccessSDK:
		profile, ok := c.SDKs[id]
		if !ok || profile.Endpoint == "" {
			return "", errors.New("请先设置比赛 SDK 地址")
		}
		endpoint = profile.Endpoint
	default:
		return "", errors.New("该接入方式不是比赛 API 或 SDK")
	}
	token, err := c.platformToken(key, endpoint)
	if err != nil || token == "" {
		return "", err
	}
	return "Token", nil
}

func (c Config) platformToken(key, endpoint string) (string, error) {
	kind, id := SplitPlatformKey(key)
	if endpoint == "" {
		return "", nil
	}
	return ReadCredential(c.Root, platformCredentialID(kind, id), platformCredentialEndpoint(kind, endpoint))
}

func (c Config) SetPlatformToken(key, value string) (Config, error) {
	kind, id := SplitPlatformKey(key)
	var endpoint string
	switch kind {
	case AccessAPI:
		profile, ok := c.APIs[id]
		if !ok || profile.Endpoint == "" {
			return c, errors.New("请先设置比赛 API 地址")
		}
		endpoint = profile.Endpoint
	case AccessSDK:
		profile, ok := c.SDKs[id]
		if !ok || profile.Endpoint == "" {
			return c, errors.New("请先设置比赛 SDK 地址")
		}
		endpoint = profile.Endpoint
	default:
		return c, errors.New("该接入方式不是比赛 API 或 SDK")
	}
	if strings.TrimSpace(value) == "" {
		return c, DeleteCredential(c.Root, platformCredentialID(kind, id))
	}
	token, err := contestToken(value, false)
	if err != nil {
		return c, err
	}
	if err := SaveCredential(c.Root, platformCredentialID(kind, id), platformCredentialEndpoint(kind, endpoint), token); err != nil {
		return c, err
	}
	return c, nil
}

func DeletePlatformCredential(root, key string) error {
	kind, id := SplitPlatformKey(key)
	return DeleteCredential(root, platformCredentialID(kind, id))
}
