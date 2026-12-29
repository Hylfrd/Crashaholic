package settings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"reflect"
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

// ValidContestEndpoint permits plaintext HTTP only on loopback. Endpoints never contain
// credentials or a query string because mcp.toml is not a secret store.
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

var contestPlaceholder = regexp.MustCompile(`(?i)^(?:token|access[_-]?token|api[_-]?key|placeholder|replace[_-]?me|change[_-]?me|(?:your|replace[_-]with|insert|put)[_-](?:[a-z0-9_-]+[_-])?(?:token|key|secret)(?:[_-]here)?|[.*x]{3,})$`)
var contestVariable = regexp.MustCompile(`^[A-Z][A-Z0-9_]*_(?:TOKEN|KEY|SECRET)$`)

// A pasted template is not a request to read this process's environment.
// A missing key is acceptable on import; a manual edit must be explicit.
func contestToken(value string, template bool) (string, error) {
	invalid := errors.New("请输入有效的 Bearer Token")
	if strings.ContainsAny(value, "\r\n\x00") {
		return "", invalid
	}
	token := strings.TrimSpace(value)
	if len(token) >= 7 && strings.EqualFold(token[:6], "Bearer") && (token[6] == ' ' || token[6] == '\t') {
		token = strings.TrimSpace(token[7:])
	}
	if token == "" || strings.EqualFold(token, "Bearer") || strings.HasPrefix(token, contestOAuthPrefix) {
		return "", invalid
	}
	if contestPlaceholder.MatchString(token) || contestVariable.MatchString(token) || strings.ContainsAny(token, "$<>{}[]%*") || strings.EqualFold(token, "REDACTED") {
		if template {
			return "", nil
		}
		return "", invalid
	}
	if !validAPIKey(token) || strings.ContainsAny(token, " ,") {
		return "", invalid
	}
	return token, nil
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
		old, exists := c.Servers[id]
		if exists && (old.URL != s.URL || old.Command != "") {
			return "", errors.New("已有同名 MCP 服务使用其他地址")
		}
		var token string
		for key, value := range s.Headers {
			if len(s.Headers) != 1 || !strings.EqualFold(key, "Authorization") {
				return "", errors.New("仅支持 Authorization: Bearer 请求头")
			}
			if token, err = contestToken(value, true); err != nil {
				return "", err
			}
		}
		lock := grantLock(c.Root, id)
		lock.Lock()
		defer lock.Unlock()
		saved, err := storedContestKey(c.Root, id, s.URL)
		if err != nil {
			return "", err
		}
		server := old
		server.URL = s.URL
		server.TokenEnv = ""
		// Import can provision a new credential, not rotate an existing one.
		// Explicit replacement or clearing is reserved for SetContestToken.
		var change *string
		if saved == "" && token != "" {
			change = &token
		}
		if _, err = c.saveContest(id, server, change); err != nil {
			return "", err
		}
		return id, nil
	}
	return "", errors.New("未提供 MCP 服务")
}

// Validate the current configuration before changing the private credential.
// On a failed key write, revert only our own edit using the same stale check.
func (c Config) saveContest(id string, server contest.Config, change *string) (Config, error) {
	previous, exists := c.Servers[id]
	changed := !exists || !reflect.DeepEqual(server, previous)
	var updated Config
	var err error
	if changed {
		updated, err = Update(c, "mcp", func(next *Config) error {
			next.Servers[id] = server
			return nil
		})
	} else {
		// Re-import and token-only edits must not rewrite the public file.
		updated, err = Load(c.Root)
		if err == nil && !reflect.DeepEqual(updated.Servers[id], server) {
			return c, errors.New("MCP 配置已更改，请重新加载")
		}
	}
	if err != nil {
		return c, err
	}
	if change == nil {
		return updated, nil
	}
	if *change == "" {
		err = DeleteCredential(c.Root, contestKeyID(id))
	} else {
		err = SaveCredential(c.Root, contestKeyID(id), "contest|"+server.URL, *change)
	}
	if err == nil {
		return updated, nil
	}
	if !changed {
		return c, err
	}
	_, undoErr := Update(updated, "mcp", func(next *Config) error {
		if exists {
			next.Servers[id] = previous
		} else {
			delete(next.Servers, id)
		}
		return nil
	})
	return c, errors.Join(err, undoErr)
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
	method, err := c.ContestAuthMethod(id)
	return method != "", err
}

func (c Config) ContestAuthMethod(id string) (string, error) {
	srv, ok := c.Servers[id]
	if !ok || srv.URL == "" {
		return "", errors.New("请先设置 MCP 地址")
	}
	token, err := storedContestKey(c.Root, id, srv.URL)
	if err != nil || token == "" {
		return "", err
	}
	if strings.HasPrefix(token, contestOAuthPrefix) {
		return "OAuth", nil
	}
	return "Token", nil
}

func (c Config) SetContestToken(id, value string) (Config, error) {
	srv, ok := c.Servers[id]
	if !ok || srv.URL == "" || srv.Command != "" {
		return c, errors.New("请先设置 MCP 地址")
	}
	if strings.TrimSpace(value) != "" {
		var err error
		value, err = contestToken(value, false)
		if err != nil {
			return c, err
		}
	} else {
		value = ""
	}
	srv.TokenEnv = ""
	lock := grantLock(c.Root, id)
	lock.Lock()
	defer lock.Unlock()
	return c.saveContest(id, srv, &value)
}

// DeleteContestCredential clears both manual tokens and OAuth grants bound to
// a contest MCP id after its public server entry has been removed.
func DeleteContestCredential(root, id string) error {
	lock := grantLock(root, id)
	lock.Lock()
	defer lock.Unlock()
	return DeleteCredential(root, contestKeyID(id))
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
		key, err = readContestKey(ctx, c.Root, id, server.URL)
		if err != nil {
			return nil, err
		}
	}
	return contest.OpenWithToken(ctx, server, key)
}
