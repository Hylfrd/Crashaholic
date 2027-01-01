package settings

import "testing"

func TestDeepSeekSearchSettingsReadCredentialFromEnvironment(t *testing.T) {
	root := t.TempDir()
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Search.TextEnabled || cfg.Search.BaseURL != DefaultDeepSeekSearchURL || cfg.Search.Count != 6 || cfg.Search.NeedContent || cfg.Search.ImageEnabled || cfg.Search.ImageCount != 10 {
		t.Fatal(cfg.Search)
	}
	t.Setenv("CTF_TEST_SEARCH_KEY", "ds-secret")
	next, err := Update(cfg, "search", func(c *Config) error {
		c.Search.Count = 7
		c.Search.NeedContent = true
		c.Search.ImageEnabled = true
		c.Search.ImageCount = 30
		c.Search.BaseURL = "https://search.example/"
		c.Search.APIKeyEnv = "CTF_TEST_SEARCH_KEY"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if next.Search.BaseURL != "https://search.example" || next.Search.APIKeyEnv != "CTF_TEST_SEARCH_KEY" || next.Search.Count != 7 || !next.Search.NeedContent || !next.Search.ImageEnabled || next.Search.ImageCount != 30 {
		t.Fatal(next.Search)
	}
	loaded, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Search != next.Search {
		t.Fatal(loaded.Search)
	}
	if key, err := ReadDeepSeekSearchKey(loaded.Search); err != nil || key != "ds-secret" {
		t.Fatalf("search key=%q err=%v", key, err)
	}
	if _, err := Update(loaded, "search", func(c *Config) error { c.Search.Count = 51; return nil }); err == nil {
		t.Fatal("invalid result count accepted")
	}
	if _, err := Update(loaded, "search", func(c *Config) error { c.Search.APIKeyEnv = "bad-name"; return nil }); err == nil {
		t.Fatal("invalid environment name accepted")
	}
}
