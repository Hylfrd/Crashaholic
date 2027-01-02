package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func contestImportFixture(t *testing.T, root string) Config {
	t.Helper()
	c, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func importServerFixture(c Config, id, endpoint, kind string, headers map[string]string) (string, error) {
	s := map[string]any{"url": endpoint}
	if kind != "" {
		s["type"] = kind
	}
	if headers != nil {
		s["headers"] = headers
	}
	input, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{id: s}})
	return c.ImportContest(strings.NewReader(string(input)))
}

func TestContestImportSupportsEnvironmentReferencesAndLocalTokens(t *testing.T) {
	const id = "example_mcp"
	const endpoint = "https://example.invalid/mcp"
	root := t.TempDir()
	c := contestImportFixture(t, root)
	if _, err := importServerFixture(c, id, endpoint, "", nil); err != nil {
		t.Fatal(err)
	}
	c = contestImportFixture(t, root)
	if got := c.ContestTokenEnv(id); got != DefaultMCPTokenEnv(id) {
		t.Fatalf("default MCP token env=%q", got)
	}
	for _, auth := range []string{"Bearer ${FIXTURE_MCP_TOKEN}", "$FIXTURE_MCP_TOKEN"} {
		next, err := Update(c, "mcp", func(cfg *Config) error { delete(cfg.Servers, id); return nil })
		if err != nil {
			t.Fatal(err)
		}
		if _, err = importServerFixture(next, id, endpoint, "http", map[string]string{"Authorization": auth}); err != nil {
			t.Fatalf("env reference rejected: %v", err)
		}
		c = contestImportFixture(t, root)
		if c.Servers[id].TokenEnv != "FIXTURE_MCP_TOKEN" {
			t.Fatalf("TokenEnv=%q", c.Servers[id].TokenEnv)
		}
	}
	t.Setenv("FIXTURE_MCP_TOKEN", "fixture-secret")
	if has, err := c.HasContestToken(id); err != nil || !has {
		t.Fatalf("environment token not detected: %v %v", has, err)
	}
	if _, err := importServerFixture(c, id, endpoint, "http", map[string]string{"Authorization": "Bearer literal-secret"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "config", "mcp.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), DefaultMCPTokenEnv(id)) || !strings.Contains(string(data), "literal-secret") || strings.Contains(string(data), "fixture-secret") {
		t.Fatalf("mcp.toml=%s", data)
	}
	if loaded := contestImportFixture(t, root).Servers[id]; loaded.Token != "literal-secret" || loaded.TokenEnv != DefaultMCPTokenEnv(id) {
		t.Fatalf("imported local token=%+v", loaded)
	}
	for _, addr := range []string{"http://localhost:8080/mcp", "http://127.0.0.1:8123", "http://[::1]:8080/mcp"} {
		if !ValidContestEndpoint(addr) {
			t.Fatalf("loopback rejected: %s", addr)
		}
	}
}

func TestContestImportUpdatesEnvReferenceAndRejectsStaleWrites(t *testing.T) {
	root := t.TempDir()
	const endpoint = "https://example.invalid/mcp"
	const id = "existing_mcp"
	stale := contestImportFixture(t, root)
	if _, err := importServerFixture(stale, id, endpoint, "http", map[string]string{"Authorization": "Bearer ${FIRST_MCP_TOKEN}"}); err != nil {
		t.Fatal(err)
	}
	first := contestImportFixture(t, root)
	if _, err := importServerFixture(first, id, endpoint, "streamable-http", nil); err != nil {
		t.Fatal(err)
	}
	if got := contestImportFixture(t, root).Servers[id].TokenEnv; got != "FIRST_MCP_TOKEN" {
		t.Fatalf("reimport without header lost env reference: %q", got)
	}
	first = contestImportFixture(t, root)
	if _, err := importServerFixture(first, id, endpoint, "http", map[string]string{"Authorization": "Bearer ${SECOND_MCP_TOKEN}"}); err != nil {
		t.Fatal(err)
	}
	if got := contestImportFixture(t, root).Servers[id].TokenEnv; got != "SECOND_MCP_TOKEN" {
		t.Fatalf("reimport did not update env reference: %q", got)
	}
	if _, err := importServerFixture(stale, id, endpoint, "http", map[string]string{"Authorization": "Bearer ${THIRD_MCP_TOKEN}"}); err == nil {
		t.Fatal("stale configuration overwrote a newer edit")
	}
	if got := contestImportFixture(t, root).Servers[id].TokenEnv; got != "SECOND_MCP_TOKEN" {
		t.Fatalf("stale edit changed configuration: %q", got)
	}
}

func TestContestImportRejectsUnsafeDefinitions(t *testing.T) {
	root := t.TempDir()
	const endpoint = "https://example.invalid/mcp"
	const id = "fixture"
	c := contestImportFixture(t, root)
	for _, addr := range []string{"http://example.invalid/", "https://user:secret@example.invalid", "https://example.invalid/?token=secret", "https://example.invalid/#secret", "https://example.invalid:65536", "https://example.invalid:"} {
		if _, err := importServerFixture(c, id, addr, "http", nil); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsafe endpoint or sensitive diagnostics")
		}
	}
	for _, headers := range []map[string]string{
		{"X-Api-Key": "secret"}, {"Authorization": "Bearer secret", "Cookie": "secret"},
		{"Authorization": "Basic secret"}, {"Authorization": "Bearer secret\r\nX-Fixture: hi"},
		{"Authorization": "Bearer ${bad name}"}, {"Authorization": "Bearer ${token}${suffix}"},
		{"Authorization": "secret", "authorization": "other"},
	} {
		if _, err := importServerFixture(c, id, endpoint, "http", headers); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsupported authentication or sensitive diagnostics")
		}
	}
	for _, raw := range []string{
		`{"mcpServers":{"a":{"url":"https://a.invalid"},"b":{"url":"https://b.invalid"}}}`,
		`{"mcpServers":{"a":{"url":"https://a.invalid","command":"ignored"}}}`,
		`{"mcpServers":{"a":{"url":"https://a.invalid"}}} {}`,
	} {
		if _, err := c.ImportContest(strings.NewReader(raw)); err == nil {
			t.Fatal("invalid server definition accepted")
		}
	}
	if _, ok := contestImportFixture(t, root).Servers[id]; ok {
		t.Fatal("failed imports left a server behind")
	}
}
