package settings

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/Autumn-27/artex/internal/contest"
)

// ImportContest reads a single HTTP MCP definition directly from stdin. Secrets
// stay out of mcp.toml and are bound to the URL used during registration.
func (c Config) ImportContest(in io.Reader) (string, error) {
	var spec struct {
		MCPServers map[string]struct {
			Type, URL string
			Headers   map[string]string
			TokenEnv  string `json:"token_env"`
		}
	}
	data, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil || len(data) >= 1<<20 || json.Unmarshal(data, &spec) != nil || len(spec.MCPServers) != 1 {
		return "", errors.New("请提供一个 HTTP MCP 服务的 JSON 配置")
	}
	for id, s := range spec.MCPServers {
		u, e := url.Parse(s.URL)
		if !credentialID.MatchString("mcp-"+id) || !credentialID.MatchString(id) || s.Type != "http" || e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", errors.New("请检查服务名及 HTTPS 地址")
		}
		if old, found := c.Servers[id]; found && (old.URL != s.URL || old.Command != "") {
			return "", errors.New("已有同名 MCP 服务使用其他地址")
		}
		if s.TokenEnv != "" && !validEnvName(s.TokenEnv) {
			return "", errors.New("令牌变量名无效")
		}
		token := strings.TrimSpace(s.Headers["Authorization"])
		if len(token) >= 7 && strings.EqualFold(token[:7], "Bearer ") {
			token = strings.TrimSpace(token[7:])
		}
		if token == "TOKEN" && len(s.Headers) == 1 && c.Servers[id].URL == s.URL {
			if key, err := ReadCredential(c.Root, "mcp-"+id, "contest|"+s.URL); err == nil && key != "" {
				return id, nil
			}
		}
		if len(s.Headers) > 1 || !validAPIKey(token) || token == "TOKEN" {
			return "", errors.New("请提供有效的 Authorization 凭据")
		}
		if e = SaveCredential(c.Root, "mcp-"+id, "contest|"+s.URL, token); e != nil {
			return "", e
		}
		_, e = Update(c, "mcp", func(next *Config) error {
			server := next.Servers[id]
			server.URL = s.URL
			if s.TokenEnv != "" {
				server.TokenEnv = s.TokenEnv
			}
			next.Servers[id] = server
			return nil
		})
		return id, e
	}
	return "", errors.New("未提供 MCP 服务")
}
func validEnvName(s string) bool {
	for i, r := range s {
		if r != '_' && !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return s != ""
}

func (c Config) OpenContest(ctx context.Context, id string) (*contest.Client, error) {
	server, ok := c.Servers[id]
	if !ok {
		return nil, errors.New("未配置比赛 MCP")
	}
	if server.URL == "" || c.Root == "" || !credentialID.MatchString("mcp-"+id) {
		return contest.Open(ctx, server)
	}
	key, err := ReadCredential(c.Root, "mcp-"+id, "contest|"+server.URL)
	if err != nil {
		return nil, errors.New("比赛凭据与地址不匹配或无法读取，请重新配置")
	}
	if key == "" && server.TokenEnv != "" && os.Getenv(server.TokenEnv) == "" {
		return nil, errors.New("未找到比赛令牌")
	}
	return contest.OpenWithToken(ctx, server, key)
}
