package settings

import (
	"testing"
)

func TestRoleModelWithProfileKeepsRoleEffortAndWindow(t *testing.T) {
	cfg := Config{
		Providers: map[string]Provider{
			"relay": {Protocol: "openai", BaseURL: "https://relay.invalid/v1"},
		},
		Models: map[string]Model{
			"relay/primary": {ProviderID: "relay", Name: "primary", Window: 128},
			"relay/backup":  {ProviderID: "relay", Name: "backup", Window: 512},
		},
		Agents: map[string]Role{
			"main":   {Model: "relay/primary", BackupModels: []string{"relay/backup"}, Effort: "max", Window: 256},
			"solver": {Model: "relay/primary", BackupModels: []string{"relay/backup"}, Effort: "high"},
		},
	}
	t.Setenv(DefaultProviderKeyEnv("relay"), "fixture")
	primary, err := cfg.Model("main")
	if err != nil {
		t.Fatal(err)
	}
	backup, err := cfg.ModelWithProfile("main", "relay/backup")
	if err != nil {
		t.Fatal(err)
	}
	if primary.ReasoningEffort != "max" || backup.ReasoningEffort != "max" ||
		primary.ContextWindowK != 256 || backup.ContextWindowK != 256 {
		t.Fatalf("role settings drifted: primary=%+v backup=%+v", primary, backup)
	}
	solver, err := cfg.ModelWithProfile("solver", "relay/backup")
	if err != nil {
		t.Fatal(err)
	}
	if solver.ReasoningEffort != "high" || solver.ContextWindowK != 512 {
		t.Fatalf("fallback model window was not used: %+v", solver)
	}
}

func TestBackupModelPersistsAndRemainsReferenced(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "providers", func(c *Config) error {
		c.Providers["relay"] = Provider{Protocol: "openai", BaseURL: "https://relay.invalid/v1"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "models", func(c *Config) error {
		c.Models["relay/primary"] = Model{ProviderID: "relay", Name: "primary", Window: 128}
		c.Models["relay/backup"] = Model{ProviderID: "relay", Name: "backup", Window: 256}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "agents", func(c *Config) error {
		role := c.Agents["solver"]
		role.Model = "relay/primary"
		role.BackupModels = []string{"relay/backup"}
		c.Agents["solver"] = role
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	role := reloaded.Agents["solver"]
	if got := role.RouteModels(); len(got) != 2 || got[0] != "relay/primary" || got[1] != "relay/backup" {
		t.Fatalf("route=%v", got)
	}
	if _, err := Update(reloaded, "models", func(c *Config) error {
		delete(c.Models, "relay/backup")
		return nil
	}); err == nil {
		t.Fatal("deleted a model still used as a backup")
	}
}
