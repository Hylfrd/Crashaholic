package main

import (
	"fmt"
	"github.com/Autumn-27/artex/internal/settings"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func check(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	c, e := settings.Load(root)
	check(t, e)
	c.Models["default"] = settings.Model{Provider: "openai", Key: "OPENAI_API_KEY", Stream: true}
	for i, id := range groups {
		p := settings.Provider{BaseURL: "https://fixture.example/v1", Proxy: "http://127.0.0.1:10808", Protocol: "openai"}
		if i == 2 {
			p.Protocol = "openai-responses"
		}
		c.Providers[id] = p
		check(t, settings.SaveCredential(root, id, p.Endpoint(), "synthetic-key"))
	}
	for n := range 19 {
		group := groups[n%3]
		name := fmt.Sprintf("fixture-%d", n)
		if n == 0 {
			name = "ccode/deepseek-v4.1-flash"
		}
		c.Models[group+"/"+name] = settings.Model{ProviderID: group, Name: name, Stream: true}
	}
	c.Models["other"] = settings.Model{Provider: "openai", Name: "example"}
	c.Agents["main"] = settings.Role{Model: "default", Timeout: 90, Turns: 30, Instructions: "keep", Effort: "high"}
	check(t, documents(filepath.Join(root, "config"), &c, true))
	return root
}
func TestGatewayMigration(t *testing.T) {
	root := fixture(t)
	dir := filepath.Join(root, "config")
	initial, e := snapshot(dir)
	check(t, e)
	msg, e := migrate(root, false)
	check(t, e)
	after, e := snapshot(dir)
	check(t, e)
	entries, e := os.ReadDir(root)
	check(t, e)
	if !maps.Equal(initial, after) || strings.Contains(msg, "synthetic-key") || len(entries) != 2 {
		t.Fatal("preview mutated configuration or disclosed a secret")
	}
	msg, e = migrate(root, true)
	check(t, e)
	if strings.Contains(msg, "synthetic-key") {
		t.Fatal("disclosed secret")
	}
	backups, e := filepath.Glob(filepath.Join(root, "sub2api-backup-*", "config"))
	check(t, e)
	if len(backups) != 1 {
		t.Fatal("expected one backup")
	}
	for file, hash := range initial {
		rel, e := filepath.Rel(dir, file)
		check(t, e)
		if hash == [32]byte{} {
			continue
		}
		got, e := snapshot(filepath.Join(backups[0], rel))
		check(t, e)
		if got[filepath.Join(backups[0], rel)] != hash {
			t.Fatalf("backup differs: %s", rel)
		}
	}
	c, e := settings.Load(root)
	check(t, e)
	if len(c.Models) != 20 || c.Models["other"].Name != "example" || len(c.Providers) != 1 || c.Agents["main"].Effort != "high" || c.Agents["main"].Instructions != "keep" {
		t.Fatal("configuration not preserved")
	}
	for i := 1; i < 19; i++ {
		alias := fmt.Sprintf("sub2api/fixture-%d", i)
		cfg, e := c.Profile(alias)
		check(t, e)
		if (cfg.Provider() == "openai-responses") != (i%3 == 2) || cfg.Proxy != "http://127.0.0.1:10808" || cfg.APIKey != "synthetic-key" || !c.Models[alias].Vision {
			t.Fatal("route changed unexpectedly")
		}
	}
	private, e := os.ReadDir(filepath.Join(dir, "private"))
	check(t, e)
	if len(private) != 1 {
		t.Fatal("legacy credentials still active")
	}
	if _, e = migrate(root, true); e == nil {
		t.Fatal("second application should be refused")
	}
}
func TestRefuseMismatchedCredentials(t *testing.T) {
	root := fixture(t)
	dir := filepath.Join(root, "config")
	c, e := settings.Load(root)
	check(t, e)
	id := groups[2]
	check(t, settings.SaveCredential(root, id, c.Providers[id].Endpoint(), "other-test-key"))
	initial, e := snapshot(dir)
	check(t, e)
	if _, e = migrate(root, true); e == nil {
		t.Fatal("merged different credentials")
	}
	after, e := snapshot(dir)
	check(t, e)
	if !maps.Equal(initial, after) {
		t.Fatal("live configuration changed")
	}
}
