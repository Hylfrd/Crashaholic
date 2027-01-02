// Package contest connects the project runtime to a configured competition MCP
// server. It never forwards arbitrary tool calls from challenge sessions.
package contest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/secureenv"
)

type Config struct {
	URL      string   `json:"url,omitempty" toml:"url,omitempty"`
	URLEnv   string   `json:"url_env,omitempty" toml:"url_env,omitempty"`
	Command  string   `json:"command,omitempty" toml:"command,omitempty"`
	Args     []string `json:"args,omitempty" toml:"args,omitempty"`
	Token    string   `json:"-" toml:"token,omitempty"`
	TokenEnv string   `json:"token_env,omitempty" toml:"token_env,omitempty"`
	// Headers maps HTTP header names to environment-variable templates such
	// as "Bearer ${COMPETITION_TOKEN}". Literal credential values are rejected.
	Headers map[string]string `json:"headers,omitempty" toml:"headers,omitempty"`
	// WorkDir and Env are runtime-only values for project-local adapters.
	WorkDir      string            `json:"-" toml:"-"`
	Env          map[string]string `json:"-" toml:"-"`
	EnvValue     map[string]string `json:"-" toml:"-"`
	HeaderValues map[string]string `json:"-" toml:"-"`
}

type Client struct {
	cfg                 Config
	http                *http.Client
	token, sid, version string
	headers             http.Header
	cmd                 *exec.Cmd
	in                  io.WriteCloser
	lines               *bufio.Scanner
	mu                  sync.Mutex
	closed              bool
	seq                 int64
	catalogMu           sync.Mutex
}

const maxResponse = 32 << 20

var (
	ErrUnauthorized = errors.New("比赛 MCP 未授权或凭据已失效，请检查对应的环境变量或本地配置")
	ErrForbidden    = errors.New("比赛 MCP 拒绝访问，请核对账号权限和所选 Agent")
)

// Open initializes one reusable MCP session. A closed session cannot be reopened.
func Open(ctx context.Context, cfg Config) (*Client, error) {
	return OpenWithToken(ctx, cfg, "")
}

// OpenWithToken accepts an endpoint-bound secret without putting it into
// exported server settings or the process environment.
func OpenWithToken(ctx context.Context, cfg Config, token string) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if (cfg.Command == "") == (cfg.URL == "") {
		return nil, errors.New("configure exactly one MCP URL or command")
	}
	c := &Client{cfg: cfg, version: "2025-06-18", token: token, headers: http.Header{}}
	for name, template := range cfg.Headers {
		value, resolved := cfg.HeaderValues[name]
		if !resolved {
			var err error
			value, err = ResolveHeaderTemplate(template)
			if err != nil {
				return nil, fmt.Errorf("invalid MCP header %s", name)
			}
		}
		c.headers.Set(name, value)
	}
	if c.token == "" && strings.TrimSpace(cfg.Token) != "" {
		c.token = strings.TrimSpace(cfg.Token)
	}
	if cfg.TokenEnv != "" && c.token == "" {
		c.token = os.Getenv(cfg.TokenEnv)
		if c.token == "" {
			return nil, errors.New("missing MCP credential")
		}
	}
	if cfg.URL != "" {
		if cfg.WorkDir != "" || len(cfg.Env) != 0 || len(cfg.EnvValue) != 0 {
			return nil, errors.New("MCP URL cannot use local work directory or environment mappings")
		}
		endpoint, err := url.Parse(cfg.URL)
		if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
			return nil, errors.New("invalid MCP endpoint")
		}
		c.http = &http.Client{}
	} else {
		cmd := exec.Command(cfg.Command, cfg.Args...)
		if cfg.WorkDir != "" {
			cmd.Dir = cfg.WorkDir
		}
		cmd.Env = secureenv.Sanitize(os.Environ())
		for destination, source := range cfg.Env {
			if !envNamePattern.MatchString(destination) || !envNamePattern.MatchString(source) {
				return nil, errors.New("invalid MCP adapter environment mapping")
			}
			value, ok := os.LookupEnv(source)
			if !ok || value == "" || len(value) > 64<<10 || strings.ContainsAny(value, "\x00\r\n") {
				return nil, errors.New("missing MCP adapter credential environment variable")
			}
			cmd.Env = secureenv.WithValue(cmd.Env, destination, value)
		}
		for destination, value := range cfg.EnvValue {
			if !envNamePattern.MatchString(destination) || len(value) > 64<<10 || strings.ContainsAny(value, "\x00\r\n") {
				return nil, errors.New("invalid MCP adapter environment value")
			}
			cmd.Env = secureenv.WithValue(cmd.Env, destination, value)
		}
		if cfg.TokenEnv != "" && c.token != "" {
			cmd.Env = secureenv.WithValue(cmd.Env, cfg.TokenEnv, c.token)
		}
		for headerName, template := range cfg.Headers {
			if _, resolved := cfg.HeaderValues[headerName]; resolved {
				continue
			}
			name, err := HeaderTemplateEnv(template)
			if err != nil {
				return nil, errors.New("invalid MCP header environment template")
			}
			if value, ok := os.LookupEnv(name); ok && strings.TrimSpace(value) != "" {
				cmd.Env = secureenv.WithValue(cmd.Env, name, value)
			}
		}
		in, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			in.Close()
			return nil, err
		}
		if err = cmd.Start(); err != nil {
			in.Close()
			out.Close()
			return nil, errors.New("could not start configured MCP adapter")
		}
		c.cmd, c.in, c.lines = cmd, in, bufio.NewScanner(out)
		c.lines.Buffer(nil, maxResponse)
	}
	var init struct{ ProtocolVersion string }
	if err := c.rpc(ctx, "initialize", map[string]any{
		"protocolVersion": c.version, "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "ctfagent", "version": "1"},
	}, &init); err != nil {
		c.Close()
		return nil, err
	}
	switch init.ProtocolVersion {
	case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
		c.version = init.ProtocolVersion
	default:
		c.Close()
		return nil, errors.New("invalid MCP protocol version")
	}
	if err := c.rpc(ctx, "notifications/initialized", map[string]any{}, nil); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.cmd != nil {
		c.in.Close()
		c.cmd.Process.Kill()
		_ = c.cmd.Wait()
	} else if c.sid != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if resp, err := c.request(ctx, http.MethodDelete, nil); err == nil {
			resp.Body.Close()
		}
	}
	return nil
}

// RPC errors deliberately omit remote text, URL queries, arguments and credentials.
func (c *Client) rpc(ctx context.Context, method string, params any, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("MCP client closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	msg := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if out != nil {
		c.seq++
		msg["id"] = c.seq
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return errors.New("invalid MCP arguments")
	}
	handle := func(line []byte) (bool, error) {
		var r struct {
			JSONRPC string
			ID      *int64
			Method  string
			Result  json.RawMessage
			Error   *struct{ Code int }
		}
		if json.Unmarshal(line, &r) != nil || r.JSONRPC != "2.0" {
			return true, errors.New("invalid MCP reply")
		}
		if r.ID == nil && r.Method != "" {
			return false, nil
		}
		if r.ID == nil || *r.ID != c.seq || r.Method != "" {
			return true, errors.New("unexpected MCP response id")
		}
		if r.Error != nil {
			return true, fmt.Errorf("MCP %s failed (%d)", method, r.Error.Code)
		}
		if out == nil || bytes.Equal(r.Result, []byte("null")) || json.Unmarshal(r.Result, out) != nil {
			return true, errors.New("invalid MCP result")
		}
		return true, nil
	}
	if c.cmd != nil {
		stop := context.AfterFunc(ctx, func() { _ = c.cmd.Process.Kill() })
		defer stop()
		if _, err = c.in.Write(append(b, '\n')); err != nil {
			return errors.New("MCP input closed")
		}
		if out == nil {
			return nil
		}
		for c.lines.Scan() {
			if done, err := handle(c.lines.Bytes()); done {
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("MCP process returned no result")
	}
	resp, err := c.request(ctx, http.MethodPost, b)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("MCP %s HTTP 401: %w", method, ErrUnauthorized)
	case http.StatusForbidden:
		return fmt.Errorf("MCP %s HTTP 403: %w", method, ErrForbidden)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("MCP %s HTTP %d", method, resp.StatusCode)
	}
	if method == "initialize" {
		c.sid = resp.Header.Get("Mcp-Session-Id")
	}
	if out == nil {
		return nil
	}
	reader := io.LimitReader(resp.Body, maxResponse+1)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(nil, maxResponse)
		var data bytes.Buffer
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data:") {
				data.WriteString(strings.TrimPrefix(line, "data:"))
				data.WriteByte('\n')
			}
			if line == "" && data.Len() > 0 {
				if done, err := handle(data.Bytes()); done {
					return err
				}
				data.Reset()
			}
		}
		return errors.New("MCP event stream ended before result")
	}
	raw, err := io.ReadAll(reader)
	if err != nil || len(raw) > maxResponse {
		return errors.New("cannot read bounded MCP reply")
	}
	done, err := handle(raw)
	if !done {
		return errors.New("MCP reply missing result")
	}
	return err
}

func (c *Client) request(ctx context.Context, method string, data []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.URL, bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("invalid MCP URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", c.version)
	if c.sid != "" {
		req.Header.Set("Mcp-Session-Id", c.sid)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for key, values := range c.headers {
		req.Header.Del(key)
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("MCP transport unavailable")
	}
	return resp, nil
}
