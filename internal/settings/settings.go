// Package settings loads only local files below the selected data root.
package settings

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/contest"
	"github.com/pelletier/go-toml/v2"
)

const MaxParallelSessions = 999

type Limits struct {
	Parallel int  `toml:"parallel_sessions"`
	Solvers  int  `toml:"solvers_per_challenge"`
	Poll     int  `toml:"poll_seconds"`
	Noa      bool `toml:"noa"`
}

const DefaultModel = "ccode/deepseek-v4.1-flash"
const DefaultWindowK = agent.DefaultWindowK

type Role struct {
	Window       int    `toml:"context_window_k"`
	Thinking     string `toml:"thinking_type"`
	Effort       string `toml:"reasoning_effort"`
	Model        string `toml:"model"`
	Instructions string `toml:"instructions"`
	Turns        int    `toml:"max_turns"`
	Timeout      int    `toml:"timeout_seconds"`
}
type Model struct {
	Protocol   string `toml:"protocol,omitempty"`
	ProviderID string `toml:"provider_id,omitempty"`
	Vision     bool   `toml:"vision"`
	Provider   string `toml:"provider"`
	Name       string `toml:"model"`
	BaseURL    string `toml:"base_url"`
	Key        string `toml:"key_env"`
	Effort     string `toml:"reasoning_effort"`
	Stream     bool   `toml:"stream"`
	Window     int    `toml:"context_window_k"`
	MaxTokens  int    `toml:"max_tokens"`
}
type Tools struct {
	ShellTimeout   int      `toml:"shell_timeout_seconds"`
	Python         string   `toml:"python,omitempty"`
	DisableShell   bool     `toml:"disable_shell,omitempty"`
	DisableSkills  bool     `toml:"disable_skills,omitempty"`
	DisableMCP     bool     `toml:"disable_tool_mcp,omitempty"`
	ReadMax        int64    `toml:"read_bytes"`
	WriteMax       int64    `toml:"write_bytes"`
	ExtensionFiles []string `toml:"extension_files,omitempty"`
	Disabled       []string `toml:"disabled,omitempty"`
}
type Config struct {
	Root      string
	Limits    Limits
	Providers map[string]Provider
	Models    map[string]Model
	Agents    map[string]Role
	Tools     Tools
	Servers   map[string]contest.Config
}

func (c Config) Model(role string) (agent.Config, error) {
	r := c.Agents[role]
	cfg, err := c.Profile(r.Model)
	if err != nil {
		return cfg, err
	}
	cfg.ContextWindowK = c.WindowK(role)
	if r.Thinking != "auto" {
		cfg.ThinkingType = r.Thinking
	}
	cfg.ReasoningEffort = r.Effort
	if r.Thinking == "disabled" {
		cfg.ReasoningEffort = ""
	}
	return cfg, nil
}

func (c Config) WindowK(role string) int {
	r := c.Agents[role]
	if r.Window > 0 {
		return r.Window
	}
	if n := c.Models[r.Model].Window; n > 0 {
		return max(32, min(n, 1000))
	}
	return DefaultWindowK
}

func Load(root string) (Config, error) {
	var c Config
	dir, err := filepath.Abs(root)
	if err != nil {
		return c, err
	}
	if _, err := os.Stat(filepath.Join(dir, "cmd", "ctfagent", "main.go")); err == nil {
		return c, errors.New("数据根不能是源码仓库，请指定 -root ./runtime")
	}
	c.Root = dir
	for _, sub := range []string{"config", "config/private", "config/skills", "project"} {
		path := filepath.Join(dir, sub)
		if err := os.MkdirAll(path, 0700); err != nil {
			return c, err
		}
		if info, e := os.Lstat(path); e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return c, fmt.Errorf("invalid directory %s", path)
		}
	}
	// Accept existing settings.toml files without exposing the retired quota
	// to the scheduler or writing it to new installations.
	settingsFile := struct {
		Limits
		IgnoredCalls int64 `toml:"calls_per_challenge,omitempty"`
	}{Limits: Limits{Parallel: MaxParallelSessions, Solvers: 4, Poll: 30}}
	c.Tools = Tools{ReadMax: 65536, WriteMax: 1048576, ShellTimeout: 120}
	c.Providers = map[string]Provider{}
	c.Models = map[string]Model{}
	if _, err := os.Lstat(filepath.Join(dir, "config", "models.toml")); errors.Is(err, os.ErrNotExist) {
		c.Models["default"] = Model{Provider: "openai", Name: DefaultModel, Key: "OPENAI_API_KEY", Stream: true, Vision: true, Window: DefaultWindowK}
	}
	c.Agents = map[string]Role{}
	for _, role := range []string{"main", "triage", "command", "solver", "writeup"} {
		timeout := 14400
		if role == "main" || role == "writeup" {
			timeout = 1800
		}
		c.Agents[role] = Role{Model: "default", Turns: 100, Timeout: timeout}
	}
	c.Servers = map[string]contest.Config{}
	files := []struct {
		name   string
		target any
	}{
		{"settings", &settingsFile}, {"tools", &c.Tools}, {"agents", &c.Agents}, {"providers", &c.Providers}, {"models", &c.Models}, {"mcp", &c.Servers},
	}
	for _, file := range files {
		path := filepath.Join(dir, "config", file.name+".toml")
		if err := loadFile(path, file.target); err != nil {
			return c, fmt.Errorf("%s: %w", path, err)
		}
	}
	for id, p := range c.Providers {
		if err := p.Validate(id); err != nil {
			return c, fmt.Errorf("提供商 %s 校验失败，%w", id, err)
		}
	}
	c.Limits = settingsFile.Limits
	if c.Tools.ShellTimeout < 1 || c.Tools.ShellTimeout > 86400 {
		return c, errors.New("shell_timeout_seconds 必须在 1 到 86400 之间")
	}
	if c.Limits.Solvers < 1 || c.Limits.Solvers > 4 {
		return c, errors.New("solvers_per_challenge 必须在 1 到 4 之间")
	}
	if c.Limits.Parallel < 1 || c.Limits.Parallel > MaxParallelSessions {
		return c, fmt.Errorf("项目并发上限须在 1 到 %d 之间", MaxParallelSessions)
	}
	if c.Limits.Poll < 1 || c.Limits.Poll > 86400 || c.Tools.ReadMax < 1 || c.Tools.WriteMax < 1 || c.Tools.ReadMax > 16<<20 || c.Tools.WriteMax > 16<<20 {
		return c, errors.New("invalid settings or tool limits")
	}
	for key, role := range c.Agents {
		// Older files kept reasoning effort on the model. Preserve it until the
		// role is explicitly set (including resetting to automatic).
		if role.Effort == "" && role.Thinking == "" {
			role.Effort = c.Models[role.Model].Effort
		}
		if role.Window != 0 && (role.Window < 32 || role.Window > 1000) {
			return c, fmt.Errorf("%s 上下文须为 32 至 1000 K", key)
		}
		if role.Thinking != "" && role.Thinking != "enabled" && role.Thinking != "disabled" && role.Thinking != "auto" {
			return c, fmt.Errorf("%s 思考模式无效", key)
		}
		c.Agents[key] = role
		if role.Timeout < 1 || role.Timeout > 604800 || role.Turns < 1 {
			return c, fmt.Errorf("invalid agent limits for %s", key)
		}
	}
	return c, nil
}

func loadFile(path string, value any) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		data, err := toml.Marshal(value)
		if err != nil {
			return err
		}
		if len(data) == 0 {
			data = []byte("# [contest]\n# url = 'https://example.invalid/mcp'\n# token_env = 'CTF_MCP_TOKEN'\n")
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err == nil {
			_, e := f.Write(data)
			return errors.Join(e, f.Close())
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return errors.New("invalid settings file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := toml.NewDecoder(strings.NewReader(string(data))).DisallowUnknownFields().Decode(value); err != nil {
		return fmt.Errorf("invalid TOML or unsupported setting: %w", err)
	}
	return nil
}
