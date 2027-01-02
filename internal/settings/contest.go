package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/contest"
)

type contestDefinition struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// ValidContestEndpoint permits plaintext HTTP only on loopback. Endpoints
// never contain credentials or a query string; tokens live in separate fields.
func ValidContestEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || strings.ContainsAny(raw, "?#\\ \t\r\n") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if p := u.Port(); p != "" {
		port, err := strconv.ParseUint(p, 10, 16)
		if err != nil || port == 0 {
			return false
		}
	}
	return u.Scheme == "https" || u.Scheme == "http" && (strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback())
}

var contestName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// contestImportedCredential accepts either an environment reference or a
// literal token. Literal tokens are stored as the profile's local config
// fallback; the environment variable still takes priority when non-empty.
func contestImportedCredential(value string) (envName, token string, err error) {
	raw := strings.TrimSpace(value)
	if len(raw) >= 7 && strings.EqualFold(raw[:6], "Bearer") && (raw[6] == ' ' || raw[6] == '\t') {
		raw = strings.TrimSpace(raw[7:])
	}
	if strings.HasPrefix(raw, "${") && strings.HasSuffix(raw, "}") {
		name := strings.TrimSpace(raw[2 : len(raw)-1])
		if !ValidEnvName(name) {
			return "", "", errors.New("请使用有效的环境变量名，例如 ${COMPETITION_TOKEN}")
		}
		return name, "", nil
	}
	if strings.HasPrefix(raw, "$") {
		name := strings.TrimSpace(strings.TrimPrefix(raw, "$"))
		if !ValidEnvName(name) {
			return "", "", errors.New("请使用有效的环境变量名，例如 ${COMPETITION_TOKEN}")
		}
		return name, "", nil
	}
	normalized, normalizeErr := normalizeSecret("MCP Token", raw)
	if normalizeErr != nil || normalized == "" || strings.ContainsAny(normalized, " \t") {
		return "", "", errors.New("请输入有效的 Bearer Token 或环境变量引用")
	}
	return "", normalized, nil
}

func (c Config) ImportContest(in io.Reader) (string, error) {
	var spec struct {
		MCPServers map[string]contestDefinition `json:"mcpServers"`
	}
	data, err := io.ReadAll(io.LimitReader(in, 1<<20))
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err != nil || len(data) >= 1<<20 || dec.Decode(&spec) != nil || dec.Decode(new(any)) != io.EOF || len(spec.MCPServers) != 1 {
		return "", errors.New("请提供一个 HTTP MCP 服务的 JSON 配置")
	}
	for id, s := range spec.MCPServers {
		switch strings.ToLower(s.Type) {
		case "", "http", "streamable-http", "streamablehttp":
		default:
			return "", errors.New("仅支持 HTTP MCP 配置")
		}
		if !contestName.MatchString(id) || !ValidContestEndpoint(s.URL) {
			return "", errors.New("请检查服务名及 HTTPS 地址（本机可用 HTTP）")
		}
		server := c.Servers[id]
		server.URL = s.URL
		if server.URLEnv == "" {
			server.URLEnv = DefaultMCPBaseURLEnv(id)
		}
		if len(s.Headers) > 0 {
			if len(s.Headers) != 1 {
				return "", errors.New("仅支持 Authorization: Bearer ${ENV_NAME} 请求头")
			}
			for key, value := range s.Headers {
				if !strings.EqualFold(key, "Authorization") {
					return "", errors.New("仅支持 Authorization: Bearer ${ENV_NAME} 请求头")
				}
				name, token, err := contestImportedCredential(value)
				if err != nil {
					return "", err
				}
				server.TokenEnv = name
				server.Token = token
			}
		}
		if server.TokenEnv == "" {
			server.TokenEnv = DefaultMCPTokenEnv(id)
		}
		if _, err = Update(c, "mcp", func(next *Config) error {
			next.Servers[id] = server
			return nil
		}); err != nil {
			return "", err
		}
		return id, nil
	}
	return "", errors.New("未提供 MCP 服务")
}

func (c Config) HasContestToken(id string) (bool, error) {
	if _, ok := c.Servers[id]; !ok {
		return false, errors.New("未配置比赛 MCP")
	}
	resolution, err := c.ContestTokenResolution(id)
	if err != nil {
		return false, err
	}
	return resolution.Value != "", nil
}

func (c Config) ContestTokenResolution(id string) (SecretResolution, error) {
	server, ok := c.Servers[id]
	if !ok {
		return SecretResolution{}, errors.New("未配置比赛 MCP")
	}
	return ResolveConfiguredSecret(c.Root, c.ContestTokenEnv(id), server.Token)
}

func (c Config) ContestURLResolution(id string) (SecretResolution, error) {
	server, ok := c.Servers[id]
	if !ok {
		return SecretResolution{}, errors.New("未配置比赛 MCP")
	}
	resolved, err := ResolveConfigValue(c.ContestURLEnv(id), server.URL)
	if err != nil {
		return SecretResolution{}, err
	}
	if resolved.Value == "" {
		return SecretResolution{}, errors.New("尚未配置比赛 MCP 地址")
	}
	if !ValidContestEndpoint(resolved.Value) {
		return SecretResolution{}, errors.New("比赛 MCP 地址须为 HTTPS，本机可使用 HTTP，且不得包含凭据、查询或片段")
	}
	return resolved, nil
}

func (c Config) OpenContest(ctx context.Context, id string) (*contest.Client, error) {
	server, ok := c.Servers[id]
	if !ok {
		return nil, errors.New("未配置比赛 MCP")
	}
	resolution, err := c.ContestTokenResolution(id)
	if err != nil {
		return nil, err
	}
	if server.Command == "" {
		urlResolution, err := c.ContestURLResolution(id)
		if err != nil {
			return nil, err
		}
		server.URL = urlResolution.Value
		// The token is already resolved (environment first, then local config).
		// Prevent the wire client from re-reading or requiring an environment
		// variable for endpoints that intentionally allow unauthenticated MCP.
		server.TokenEnv = ""
	}
	if server.URL != "" && len(server.Headers) != 0 {
		server.HeaderValues = map[string]string{}
		for name, template := range server.Headers {
			envName, err := contest.HeaderTemplateEnv(template)
			if err != nil {
				return nil, err
			}
			resolution, err := ResolveSecret(c.Root, envName)
			if err != nil {
				return nil, err
			}
			value, err := contest.ApplyHeaderTemplate(template, resolution.Value)
			if err != nil {
				return nil, err
			}
			server.HeaderValues[name] = value
		}
	} else if server.URL == "" && len(server.Headers) != 0 {
		server.HeaderValues = map[string]string{}
		server.EnvValue = map[string]string{}
		for name, template := range server.Headers {
			envName, err := contest.HeaderTemplateEnv(template)
			if err != nil {
				return nil, err
			}
			resolution, err := ResolveSecret(c.Root, envName)
			if err != nil {
				return nil, err
			}
			value, err := contest.ApplyHeaderTemplate(template, resolution.Value)
			if err != nil {
				return nil, err
			}
			server.HeaderValues[name] = value
			server.EnvValue[envName] = resolution.Value
		}
	}
	return contest.OpenWithToken(ctx, server, resolution.Value)
}
