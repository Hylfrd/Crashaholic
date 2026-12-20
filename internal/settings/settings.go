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

type Limits struct {
	Parallel int   `toml:"parallel_sessions"`
	Calls    int64 `toml:"calls_per_challenge"`
	Poll     int   `toml:"poll_seconds"`
	Noa      bool  `toml:"noa"`
}
type Role struct {
	Model        string `toml:"model"`
	Instructions string `toml:"instructions"`
	Turns        int    `toml:"max_turns"`
	Timeout      int    `toml:"timeout_seconds"`
}
type Model struct {
	Provider  string `toml:"provider"`
	Name      string `toml:"model"`
	BaseURL   string `toml:"base_url"`
	Key       string `toml:"key_env"`
	Effort    string `toml:"reasoning_effort"`
	Stream    bool   `toml:"stream"`
	Window    int    `toml:"context_window_k"`
	MaxTokens int    `toml:"max_tokens"`
}
type Tools struct {
	ReadMax  int64 `toml:"read_bytes"`
	WriteMax int64 `toml:"write_bytes"`
}
type Config struct {
	Root    string
	Limits  Limits
	Models  map[string]Model
	Agents  map[string]Role
	Tools   Tools
	Servers map[string]contest.Config
}

func (c Config) Model(role string) (agent.Config, error) {
	m, ok := c.Models[c.Agents[role].Model]
	if !ok || m.Name == "" {
		return agent.Config{}, fmt.Errorf("%s 尚未在 config/models.toml 配置模型", role)
	}
	if m.Provider != "openai" && m.Provider != "openai-responses" && m.Provider != "anthropic" {
		return agent.Config{}, errors.New("unsupported model provider")
	}
	key := os.Getenv(m.Key)
	if m.Key == "" {
		// Do not let the SDK send a global provider key to a keyless local server.
		key = "local-no-auth"
	}
	if m.Key != "" && key == "" {
		return agent.Config{}, fmt.Errorf("模型缺少环境变量 %s", m.Key)
	}
	cfg := agent.ConfigFrom(m.Provider, m.Name, m.BaseURL, key, "")
	cfg.ReasoningEffort = m.Effort
	cfg.Stream = m.Stream
	cfg.ContextWindowK = m.Window
	cfg.MaxTokens = m.MaxTokens
	return cfg, nil
}

func Load(root string) (Config, error) {
	var c Config
	dir, err := filepath.Abs(root)
	if err != nil {
		return c, err
	}
	if _, err := os.Stat(filepath.Join(dir, "config", "config.go")); err == nil {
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
	c.Limits = Limits{Parallel: 4, Calls: 200, Poll: 30}
	c.Tools = Tools{ReadMax: 65536, WriteMax: 1048576}
	c.Models = map[string]Model{"default": {Provider: "openai", Key: "OPENAI_API_KEY", Stream: true}}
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
		{"settings", &c.Limits}, {"tools", &c.Tools}, {"agents", &c.Agents}, {"models", &c.Models}, {"mcp", &c.Servers},
	}
	for _, file := range files {
		path := filepath.Join(dir, "config", file.name+".toml")
		if err := loadFile(path, file.target); err != nil {
			return c, fmt.Errorf("%s: %w", path, err)
		}
	}
	if c.Limits.Parallel < 1 || c.Limits.Parallel > 64 || c.Limits.Calls < 1 || c.Limits.Poll < 1 || c.Limits.Poll > 86400 || c.Tools.ReadMax < 1 || c.Tools.WriteMax < 1 || c.Tools.ReadMax > 16<<20 || c.Tools.WriteMax > 16<<20 {
		return c, errors.New("invalid settings or tool limits")
	}
	for key, role := range c.Agents {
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
