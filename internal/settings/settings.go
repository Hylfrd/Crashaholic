// Package settings loads only local files below the selected data root.
package settings

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/pelletier/go-toml/v2"
)

const MaxParallelSessions = 999

type Limits struct {
	Parallel int    `toml:"parallel_sessions"`
	Solvers  int    `toml:"solvers_per_challenge"`
	Proxy    string `toml:"proxy,omitempty"`
}

const DefaultWindowK = agent.DefaultWindowK

type Role struct {
	Enabled      *bool    `toml:"enabled,omitempty"`
	Window       int      `toml:"context_window_k,omitempty"`
	Effort       string   `toml:"reasoning_effort,omitempty"`
	Model        string   `toml:"model"`
	BackupModels []string `toml:"backup_models,omitempty"`
}

// RouteModels returns the ordered primary and backup model profile IDs.
func (r Role) RouteModels() []string {
	out := make([]string, 0, 1+len(r.BackupModels))
	if r.Model != "" {
		out = append(out, r.Model)
	}
	return append(out, r.BackupModels...)
}

func (r Role) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

type Model struct {
	Protocol   string `toml:"protocol,omitempty"`
	ProviderID string `toml:"provider_id,omitempty"`
	Vision     bool   `toml:"vision"`
	Name       string `toml:"model"`
	Stream     bool   `toml:"stream"`
	Window     int    `toml:"context_window_k,omitempty"`
	MaxTokens  int    `toml:"max_tokens,omitempty"`
}
type Config struct {
	Root      string
	Limits    Limits
	Providers map[string]Provider
	Models    map[string]Model
	Agents    map[string]Role
	Tools     Tools
	Servers   map[string]contest.Config
	APIs      map[string]APIConfig
	SDKs      map[string]SDKConfig
	Search    SearchConfig
}

func (c Config) Model(role string) (agent.Config, error) {
	r := c.Agents[role]
	return c.ModelWithProfile(role, r.Model)
}

// ModelWithProfile builds a role configuration using one specific model
// profile. Reasoning effort and an explicitly configured role window remain
// role-wide, including while a backup is active.
func (c Config) ModelWithProfile(role, profile string) (agent.Config, error) {
	r := c.Agents[role]
	if profile == "" {
		profile = r.Model
	}
	cfg, err := c.Profile(profile)
	if err != nil {
		return cfg, err
	}
	cfg.ContextWindowK = c.windowK(role, profile)
	cfg.ReasoningEffort = r.Effort
	return cfg, nil
}

func (c Config) WindowK(role string) int {
	r := c.Agents[role]
	return c.windowK(role, r.Model)
}

func (c Config) windowK(role, profile string) int {
	r := c.Agents[role]
	if r.Window > 0 {
		return r.Window
	}
	if n := c.Models[profile].Window; n > 0 {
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
	for _, sub := range []string{"config", "config/skills", "project"} {
		path := filepath.Join(dir, sub)
		if err := os.MkdirAll(path, 0700); err != nil {
			return c, err
		}
		if info, e := os.Lstat(path); e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return c, fmt.Errorf("invalid directory %s", path)
		}
	}
	c.Limits = Limits{Parallel: MaxParallelSessions, Solvers: 4}
	c.Tools, err = LoadTools(dir)
	if err != nil {
		return c, err
	}
	c.Providers = map[string]Provider{}
	c.Models = map[string]Model{}
	c.Agents = map[string]Role{}
	for _, role := range []string{"main", "triage", "command", "solver", "writeup"} {
		c.Agents[role] = Role{Model: "default", Effort: "max"}
	}
	for _, role := range []string{"gpt_helper", "gemini_helper"} {
		enabled := true
		c.Agents[role] = Role{Model: "default", Effort: "max", Enabled: &enabled}
	}
	c.Servers = map[string]contest.Config{}
	c.APIs = map[string]APIConfig{}
	c.SDKs = map[string]SDKConfig{}
	c.Search = DefaultSearchConfig()
	files := []struct {
		name   string
		target any
	}{
		{"settings", &c.Limits}, {"agents", &c.Agents}, {"providers", &c.Providers}, {"models", &c.Models}, {"mcp", &c.Servers},
		{"api", &c.APIs}, {"sdk", &c.SDKs}, {"search", &c.Search},
	}
	for _, file := range files {
		path := filepath.Join(dir, "config", file.name+".toml")
		if err := loadFile(path, file.target); err != nil {
			return c, fmt.Errorf("%s: %w", path, err)
		}
	}
	if err := c.Search.Validate(); err != nil {
		return c, fmt.Errorf("search.toml: %w", err)
	}
	applyCredentialEnvDefaults(&c)
	for id, profile := range c.APIs {
		profile.Normalize()
		if err := profile.Validate(id); err != nil {
			return c, fmt.Errorf("api.toml: %w", err)
		}
		c.APIs[id] = profile
	}
	for id, profile := range c.SDKs {
		profile.Normalize()
		if err := profile.Validate(id); err != nil {
			return c, fmt.Errorf("sdk.toml: %w", err)
		}
		c.SDKs[id] = profile
	}
	for id, server := range c.Servers {
		if server.URLEnv != "" && !ValidEnvName(server.URLEnv) {
			return c, fmt.Errorf("mcp.toml: %s 的 url_env 无效", id)
		}
		if server.TokenEnv != "" && !ValidEnvName(server.TokenEnv) {
			return c, fmt.Errorf("mcp.toml: %s 的 token_env 无效", id)
		}
		if server.Token != "" {
			if normalized, err := normalizeSecret("MCP Token", server.Token); err != nil || normalized == "" {
				return c, fmt.Errorf("mcp.toml: %s 的本地 token 格式无效", id)
			}
		}
	}
	for id, p := range c.Providers {
		if err := p.Validate(id); err != nil {
			return c, fmt.Errorf("提供商 %s 校验失败，%w", id, err)
		}
	}
	for role, r := range c.Agents {
		seen := map[string]bool{}
		for _, profile := range r.RouteModels() {
			if seen[profile] {
				return c, fmt.Errorf("角色 %s 的模型路由包含重复项 %s", role, profile)
			}
			seen[profile] = true
			if profile == r.Model {
				if _, ok := c.Models[profile]; !ok && profile != "default" {
					return c, fmt.Errorf("角色 %s 使用未配置的模型 %s", role, profile)
				}
				continue
			}
			if model, ok := c.Models[profile]; !ok || model.Name == "" {
				return c, fmt.Errorf("角色 %s 使用未配置的备用模型 %s", role, profile)
			}
		}
	}
	if err := c.Limits.validate(); err != nil {
		return c, err
	}
	if c.Tools.ShellTimeout < 1 || c.Tools.ShellTimeout > 86400 {
		return c, errors.New("shell_timeout_seconds 必须在 1 到 86400 之间")
	}
	if c.Tools.ReadMax < 1 || c.Tools.WriteMax < 1 || c.Tools.ReadMax > 16<<20 || c.Tools.WriteMax > 16<<20 {
		return c, errors.New("invalid settings or tool limits")
	}
	for key, role := range c.Agents {
		if role.Window != 0 && (role.Window < 32 || role.Window > 1000) {
			return c, fmt.Errorf("%s 上下文须为 32 至 1000 K", key)
		}
	}
	// Existing role files predate the helper switch. Omission means enabled so
	// adding the field does not silently turn either helper off after upgrade.
	for _, role := range []string{"gpt_helper", "gemini_helper"} {
		r := c.Agents[role]
		if r.Enabled == nil {
			enabled := true
			r.Enabled = &enabled
			c.Agents[role] = r
		}
	}
	return c, nil
}

func applyCredentialEnvDefaults(c *Config) {
	for id, profile := range c.APIs {
		if profile.EndpointEnv == "" {
			profile.EndpointEnv = DefaultAPIBaseURLEnv(id)
		}
		if profile.TokenEnv == "" {
			profile.TokenEnv = DefaultAPITokenEnv(id)
		}
		c.APIs[id] = profile
	}
	for id, server := range c.Servers {
		if server.URL != "" {
			if server.URLEnv == "" {
				server.URLEnv = DefaultMCPBaseURLEnv(id)
			}
			if server.TokenEnv == "" {
				server.TokenEnv = DefaultMCPTokenEnv(id)
			}
		}
		c.Servers[id] = server
	}
	for id, provider := range c.Providers {
		if provider.BaseURLEnv == "" {
			provider.BaseURLEnv = DefaultProviderBaseURLEnv(id)
		}
		if provider.APIKeyEnv == "" {
			provider.APIKeyEnv = DefaultProviderKeyEnv(id)
		}
		c.Providers[id] = provider
	}
}

func loadFile(path string, value any) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		data, err := toml.Marshal(value)
		if err != nil {
			return err
		}
		if len(data) == 0 {
			return nil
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
