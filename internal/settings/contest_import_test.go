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

func TestContestImportPublicAndTemplate(t *testing.T) {
	const id = "ExampleMCP"
	root := t.TempDir()
	const endpoint = "https://example.invalid/mcp"
	t.Setenv("FIXTURE_MCP_TOKEN", "never-import-me")
	for _, auth := range []string{"", "Bearer TOKEN", "Bearer ${FIXTURE_MCP_TOKEN}", "$FIXTURE_MCP_TOKEN", "Bearer %FIXTURE_MCP_TOKEN%", "Bearer YOUR_API_KEY", "Bearer <your-token>", "{{TOKEN}}", "Bearer ***", "Bearer FIXTURE_MCP_TOKEN"} {
		c := contestImportFixture(t, root)
		var headers map[string]string
		if auth != "" {
			headers = map[string]string{"Authorization": auth}
		}
		got, err := importServerFixture(c, id, endpoint, "", headers)
		if err != nil || got != id {
			t.Fatalf("invalid public import: %v", err)
		}
		c = contestImportFixture(t, root)
		if c.Servers[id].URL != endpoint || c.Servers[id].TokenEnv != "" {
			t.Fatal("configuration was not anonymous")
		}
		if key, err := readContestKey(t.Context(), root, id, endpoint); err != nil || key != "" {
			t.Fatal("placeholder became a credential")
		}
	}
	for _, addr := range []string{"http://localhost:8080/mcp", "http://127.0.0.1:8123", "http://[::1]:8080/mcp"} {
		if !ValidContestEndpoint(addr) {
			t.Fatalf("loopback rejected: %s", addr)
		}
	}
}

func TestContestImportRetainsCredential(t *testing.T) {
	root := t.TempDir()
	const endpoint = "https://example.invalid/mcp"
	const id = "Existing_MCP"
	c := contestImportFixture(t, root)
	if _, err := importServerFixture(c, id, endpoint, "http", map[string]string{"authorization": "bEaReR first.example+fixture=="}); err != nil {
		t.Fatal(err)
	}
	c = contestImportFixture(t, root)
	read := func(want string) {
		t.Helper()
		raw, err := ReadCredential(root, contestKeyID(id), "contest|"+endpoint)
		if err != nil || raw != want {
			t.Fatal("credential was not preserved")
		}
	}
	read("first.example+fixture==")
	for _, auth := range []string{"", "Bearer TOKEN", "Bearer ignored-rotation"} {
		var headers map[string]string
		if auth != "" {
			headers = map[string]string{"Authorization": auth}
		}
		if _, err := importServerFixture(c, id, endpoint, "streamable-http", headers); err != nil {
			t.Fatal(err)
		}
		read("first.example+fixture==")
	}
	if _, err := c.SetContestToken(id, "Bearer ${FIXTURE_MCP_TOKEN}"); err == nil {
		t.Fatal("manual placeholder accepted")
	}
	if _, err := c.SetContestToken(id, "manual-value"); err != nil {
		t.Fatal(err)
	}
	read("manual-value")
	if err := SaveCredential(root, contestKeyID(id), "contest|"+endpoint, contestOAuthPrefix+"fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := importServerFixture(c, id, endpoint, "", map[string]string{"Authorization": "Bearer ignored"}); err != nil {
		t.Fatal(err)
	}
	read(contestOAuthPrefix + "fixture")
	data, err := os.ReadFile(filepath.Join(root, "config", "mcp.toml"))
	if err != nil || strings.Contains(string(data), "fixture") || strings.Contains(string(data), "manual-value") || strings.Contains(string(data), "ignored") {
		t.Fatal("private credential leaked to public metadata")
	}
}

func TestContestImportRejectsUnsafeAndStaleEdits(t *testing.T) {
	root := t.TempDir()
	const endpoint = "https://example.invalid/mcp"
	const id = "fixture"
	stale := contestImportFixture(t, root)
	for _, addr := range []string{"http://example.invalid/", "https://user:secret@example.invalid", "https://example.invalid/?token=secret", "https://example.invalid/#secret", "https://example.invalid:65536", "https://example.invalid:"} {
		if _, err := importServerFixture(stale, id, addr, "http", nil); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsafe endpoint or sensitive diagnostics")
		}
	}
	for _, headers := range []map[string]string{{"X-Api-Key": "secret"}, {"Authorization": "Bearer secret", "Cookie": "secret"}, {"Authorization": "Basic secret"}, {"Authorization": "Bearer secret\r\nX-Fixture: hi"}, {"Authorization": "Bearer " + contestOAuthPrefix + "secret"}, {"Authorization": "secret", "authorization": "other"}} {
		if _, err := importServerFixture(stale, id, endpoint, "http", headers); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsupported authentication or sensitive diagnostics")
		}
	}
	for _, raw := range []string{`{"mcpServers":{"a":{"url":"https://a.invalid"},"b":{"url":"https://b.invalid"}}}`, `{"mcpServers":{"a":{"url":"https://a.invalid","command":"ignored"}}}`, `{"mcpServers":{"a":{"url":"https://a.invalid"}}} {}`} {
		if _, err := stale.ImportContest(strings.NewReader(raw)); err == nil {
			t.Fatal("invalid server definition accepted")
		}
	}
	if _, err := importServerFixture(stale, id, "https://other.invalid/", "", map[string]string{"Authorization": "Bearer original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := importServerFixture(stale, id, endpoint, "http", map[string]string{"Authorization": "Bearer new-secret"}); err == nil {
		t.Fatal("stale overwrite was not rejected")
	}
	if key, err := ReadCredential(root, contestKeyID(id), "contest|https://other.invalid/"); err != nil || key != "original" {
		t.Fatal("failed edit changed private credentials")
	}
	c := contestImportFixture(t, root)
	if _, err := importServerFixture(c, "oversized", endpoint, "", map[string]string{"Authorization": "Bearer " + strings.Repeat("a", maxCredentialBytes)}); err == nil {
		t.Fatal("oversized credential accepted")
	}
	if _, ok := contestImportFixture(t, root).Servers["oversized"]; ok {
		t.Fatal("failed key write left a new server behind")
	}
}
