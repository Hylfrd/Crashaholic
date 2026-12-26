package settings

import (
	"testing"
)

func TestDeepSeekSearchSettingsAndCredential(t *testing.T) {
	root := t.TempDir()
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Search.TextEnabled || cfg.Search.BaseURL != DefaultDeepSeekSearchURL || cfg.Search.Count != 6 || cfg.Search.NeedContent || cfg.Search.ImageEnabled || cfg.Search.ImageCount != 10 {
		t.Fatal(cfg.Search)
	}
	next, err := Update(cfg, "search", func(c *Config) error {
		c.Search.Count = 7
		c.Search.NeedContent = true
		c.Search.ImageEnabled = true
		c.Search.ImageCount = 30
		c.Search.BaseURL = "https://search.example/"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if next.Search.BaseURL != "https://search.example" || next.Search.Count != 7 || !next.Search.NeedContent || !next.Search.ImageEnabled || next.Search.ImageCount != 30 {
		t.Fatal(next.Search)
	}
	loaded, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Search != next.Search {
		t.Fatal(loaded.Search)
	}
	if _, err := Update(loaded, "search", func(c *Config) error { c.Search.Count = 51; return nil }); err == nil {
		t.Fatal("invalid result count accepted")
	}
	if _, err := Update(loaded, "search", func(c *Config) error { c.Search.ImageCount = 51; return nil }); err == nil {
		t.Fatal("invalid image result count accepted")
	}
	if err := SetDeepSeekSearchKey(root, loaded.Search.BaseURL, "ds-secret"); err != nil {
		t.Fatal(err)
	}
	key, err := ReadDeepSeekSearchKey(root, loaded.Search.BaseURL)
	if err != nil || key != "ds-secret" {
		t.Fatal(key, err)
	}
	if _, err := ReadDeepSeekSearchKey(root, "https://other.example"); err == nil {
		t.Fatal("key was not bound to the configured endpoint")
	}
	if err := SetDeepSeekSearchKey(root, loaded.Search.BaseURL, ""); err != nil {
		t.Fatal(err)
	}
	if key, err := ReadDeepSeekSearchKey(root, loaded.Search.BaseURL); err != nil || key != "" {
		t.Fatal(key, err)
	}
}

func TestLegacyBraveCredentialIsRemoved(t *testing.T) {
	root := t.TempDir()
	if err := SaveCredential(root, "brave-image-search", "images|https://api.search.brave.com", "brave-secret"); err != nil {
		t.Fatal(err)
	}
	if key, err := ReadCredential(root, "brave-image-search", "images|https://api.search.brave.com"); err != nil || key == "" {
		t.Fatalf("fixture credential missing: %q %v", key, err)
	}
	if _, err := Load(root); err != nil {
		t.Fatal(err)
	}
	if key, err := ReadCredential(root, "brave-image-search", "images|https://api.search.brave.com"); err != nil || key != "" {
		t.Fatalf("legacy Brave credential was not removed: %q %v", key, err)
	}
}
