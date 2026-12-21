package settings

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"regexp"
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
		}
	}
	data, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil || len(data) >= 1<<20 || json.Unmarshal(data, &spec) != nil || len(spec.MCPServers) != 1 {
		return "", errors.New("请提供一个 HTTP MCP 服务的 JSON 配置")
	}
	for id, s := range spec.MCPServers {
		u, e := url.Parse(s.URL)
		if !contestName.MatchString(id) || s.Type != "http" || e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", errors.New("请检查服务名及 HTTPS 地址")
		}
		if old, found := c.Servers[id]; found && (old.URL != s.URL || old.Command != "") {
			return "", errors.New("已有同名 MCP 服务使用其他地址")
		}
		token := strings.TrimSpace(s.Headers["Authorization"])
		if len(token) >= 7 && strings.EqualFold(token[:7], "Bearer ") {
			token = strings.TrimSpace(token[7:])
		}
		if token == "TOKEN" && len(s.Headers) == 1 && c.Servers[id].URL == s.URL {
			if key, err := ReadCredential(c.Root, contestKeyID(id), "contest|"+s.URL); err == nil && key != "" {
				return id, nil
			}
		}
		if len(s.Headers) > 1 || !validAPIKey(token) || token == "TOKEN" {
			return "", errors.New("请提供有效的 Authorization 凭据")
		}
		if e = SaveCredential(c.Root, contestKeyID(id), "contest|"+s.URL, token); e != nil {
			return "", e
		}
		_, e = Update(c, "mcp", func(next *Config) error {
			server := next.Servers[id]
			server.URL = s.URL
			server.TokenEnv = ""
			next.Servers[id] = server
			return nil
		})
		return id, e
	}
	return "", errors.New("未提供 MCP 服务")
}

// Preserve existing private files. Older TUI profiles also allow uppercase
// and long names that cannot be used verbatim as credential IDs.
var contestName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func contestKeyID(id string) string {
	if credentialID.MatchString("mcp-" + id) {
		return "mcp-" + id
	}
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("contest-%x", sum[:20])
}

func (c Config) HasContestToken(id string) (bool, error) {
	srv, ok := c.Servers[id]
	if !ok || srv.URL == "" {
		return false, errors.New("请先设置 MCP 地址")
	}
	token, err := ReadCredential(c.Root, contestKeyID(id), "contest|"+srv.URL)
	return token != "", err
}

func (c Config) SetContestToken(id, value string) (Config, error) {
	srv, ok := c.Servers[id]
	if !ok || srv.URL == "" || srv.Command != "" {
		return c, errors.New("请先设置 MCP 地址")
	}
	value = strings.TrimSpace(value)
	clearToken := value == ""
	if len(value) >= 7 && strings.EqualFold(value[:7], "Bearer ") {
		value = strings.TrimSpace(value[7:])
	}
	if !clearToken && (!validAPIKey(value) || strings.Contains(value, " ") || strings.EqualFold(value, "Bearer")) {
		return c, errors.New("请输入有效的 Token")
	}
	current, err := Load(c.Root)
	if err != nil {
		return c, err
	}
	if !reflect.DeepEqual(current.Servers[id], srv) {
		return c, errors.New("MCP 配置已更改，请重新加载")
	}
	if clearToken {
		err = DeleteCredential(c.Root, contestKeyID(id))
	} else {
		err = SaveCredential(c.Root, contestKeyID(id), "contest|"+srv.URL, value)
	}
	if err != nil {
		return c, err
	}
	if srv.TokenEnv == "" {
		return current, nil
	}
	return Update(current, "mcp", func(next *Config) error {
		srv.TokenEnv = ""
		next.Servers[id] = srv
		return nil
	})
}

func (c Config) OpenContest(ctx context.Context, id string) (*contest.Client, error) {
	server, ok := c.Servers[id]
	if !ok {
		return nil, errors.New("未配置比赛 MCP")
	}
	if server.URL == "" {
		return contest.Open(ctx, server)
	}
	// HTTP credentials are bound to this exact URL. Never fall back to an
	// inherited environment variable when the user clears or changes a token.
	server.TokenEnv = ""
	var key string
	if c.Root != "" {
		var err error
		key, err = ReadCredential(c.Root, contestKeyID(id), "contest|"+server.URL)
		if err != nil {
			return nil, errors.New("比赛 Token 与地址不匹配或无法读取，请重新设置")
		}
	}
	return contest.OpenWithToken(ctx, server, key)
}
