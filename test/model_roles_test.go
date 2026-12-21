package test

import (
	"github.com/Autumn-27/artex/internal/settings"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyAndProviderRoles(t *testing.T) {
	root := t.TempDir()
	_, err := settings.Load(root)
	check(t, err)
	t.Setenv("TEST_LEGACY_TOKEN", "only-for-legacy")
	t.Setenv("TEST_OVERRIDE_TOKEN", "only-for-provider")
	check(t, os.WriteFile(filepath.Join(root, "config", "models.toml"), []byte(`[default]
provider="openai"
model="legacy"
base_url="https://old.example/v1"
key_env="TEST_LEGACY_TOKEN"
stream=true
`), 0600))
	cfg, err := settings.Load(root)
	check(t, err)
	cfg, err = settings.Update(cfg, "providers", func(c *settings.Config) error {
		c.Providers["new"] = settings.Provider{Protocol: "anthropic", BaseURL: "https://test.example/v1/", Key: "TEST_OVERRIDE_TOKEN"}
		return nil
	})
	check(t, err)
	cfg, err = settings.Update(cfg, "models", func(c *settings.Config) error {
		c.Models["writer"] = settings.Model{ProviderID: "new", Name: "writer", Window: 80, MaxTokens: 1500}
		c.Models["reviewer"] = settings.Model{ProviderID: "new", Name: "reviewer", Stream: true}
		return nil
	})
	check(t, err)
	_, err = settings.Update(cfg, "agents", func(c *settings.Config) error {
		for role, alias := range map[string]string{"writeup": "writer", "triage": "reviewer"} {
			r := c.Agents[role]
			r.Model = alias
			c.Agents[role] = r
		}
		return nil
	})
	check(t, err)
	cfg, err = settings.Load(root)
	check(t, err)
	main, e := cfg.Model("main")
	check(t, e)
	writer, e := cfg.Model("writeup")
	check(t, e)
	triage, e := cfg.Model("triage")
	check(t, e)
	if main.APIKey != "only-for-legacy" || main.Model != "legacy" || main.BaseURL != "https://old.example/v1" || !main.Stream {
		t.Fatal("legacy mapping changed")
	}
	if writer.APIKey != "only-for-provider" || writer.Provider() != "anthropic" || writer.BaseURL != "https://test.example" || writer.Model != "writer" || writer.ContextWindowK != 80 || writer.MaxTokens != 1500 || writer.Stream {
		t.Fatal("wrong provider model")
	}
	if triage.Model != "reviewer" || triage.APIKey != writer.APIKey || !triage.Stream {
		t.Fatal("role-specific parameters lost")
	}
}
