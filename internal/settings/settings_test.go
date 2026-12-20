package settings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigReopen(t *testing.T) {
	root := t.TempDir()
	if _, err := Load(root); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "config", "mcp.toml")
	sample := "[sample]\nurl='http://localhost:7999/mcp'\ntoken_env='LOCAL_MCP_TEST'\n[sample.mapping.submit]\ntool='send'\n[sample.mapping.submit.params]\nid='item'\nflag='answer'\n"
	if err := os.WriteFile(file, []byte(sample), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "models.toml"), []byte("[default]\nprovider='openai'\nmodel='fixture'\nkey_env='TEST_LOCAL_KEY'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_LOCAL_KEY", "fixture")
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Servers["sample"].Mapping["submit"].Params["flag"] != "answer" || cfg.Servers["sample"].TokenEnv != "LOCAL_MCP_TEST" {
		t.Fatal("MCP configuration not loaded")
	}
	if m, e := cfg.Model("solver"); e != nil || m.Model != "fixture" || m.APIKey != "fixture" {
		t.Fatal("model configuration not resolved")
	}
	if err := os.WriteFile(file, []byte("broken = ["), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Load(root); err == nil {
		t.Fatal("bad TOML accepted")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "broken = [" {
		t.Fatal("bad configuration was overwritten")
	}
}
