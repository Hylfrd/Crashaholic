package settings

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/contest"
)

const credentialStoreFixture = "CTFAGENT_TEST_ENCRYPTED_CREDENTIAL"
const stdioCredentialHelperMarker = "GO_WANT_CTFAGENT_STDIO_CREDENTIAL_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(stdioCredentialHelperMarker) == "1" {
		os.Exit(runContestStdioCredentialHelper())
	}
	os.Exit(m.Run())
}

func TestCredentialStoreResolutionPriorityAndEncryption(t *testing.T) {
	root := t.TempDir()
	const configured = "configured-credential-value-that-must-not-appear-in-ciphertext"
	t.Setenv(credentialStoreFixture, "")
	if err := SetCredential(root, credentialStoreFixture, " Bearer "+configured+" "); err != nil {
		t.Fatal(err)
	}

	resolution, err := ResolveSecret(root, credentialStoreFixture)
	if err != nil || resolution.Value != configured || resolution.Source != "config" {
		t.Fatalf("missing and empty environment must use encrypted config: %+v err=%v", resolution, err)
	}
	t.Setenv(credentialStoreFixture, " \t ")
	resolution, err = ResolveSecret(root, credentialStoreFixture)
	if err != nil || resolution.Value != configured || resolution.Source != "config" {
		t.Fatalf("blank environment must use encrypted config: %+v err=%v", resolution, err)
	}
	t.Setenv(credentialStoreFixture, "Bearer environment-credential")
	resolution, err = ResolveSecret(root, credentialStoreFixture)
	if err != nil || resolution.Value != "environment-credential" || resolution.Source != "env" {
		t.Fatalf("non-empty environment must take priority: %+v err=%v", resolution, err)
	}

	encrypted, err := os.ReadFile(filepath.Join(root, "config", "private", "credentials.enc"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, []byte(configured)) || bytes.Contains(encrypted, []byte(credentialStoreFixture)) ||
		bytes.Contains(encrypted, []byte("environment-credential")) {
		t.Fatal("encrypted credential file contains plaintext names or values")
	}
	names, err := StoredCredentialNames(root)
	if err != nil || len(names) != 1 || names[0] != credentialStoreFixture {
		t.Fatalf("stored names=%v err=%v", names, err)
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{
			filepath.Join(root, "config", "private"):                    0700,
			filepath.Join(root, "config", "private", "credentials.key"): 0600,
			filepath.Join(root, "config", "private", "credentials.enc"): 0600,
		} {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != want {
				t.Fatalf("%s mode=%o want=%o err=%v", path, info.Mode().Perm(), want, err)
			}
		}
	}
}

func TestCredentialStoreDeleteAndStatusesDoNotExposeValues(t *testing.T) {
	root := t.TempDir()
	name := "CTFAGENT_TEST_DELETE_CREDENTIAL"
	t.Setenv(name, "")
	secret := "status-secret-that-must-not-be-marshaled"
	if err := SetCredential(root, name, secret); err != nil {
		t.Fatal(err)
	}
	statuses, err := CredentialStatuses(root)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, status := range statuses {
		if status.Name == name {
			found = status.Source == "config" && status.Value == ""
		}
	}
	if !found {
		t.Fatalf("configured status missing: %+v", statuses)
	}
	raw, err := json.Marshal(statuses)
	if err != nil || bytes.Contains(raw, []byte(secret)) {
		t.Fatalf("status output exposed a credential: %s err=%v", raw, err)
	}
	removed, err := DeleteCredential(root, name)
	if err != nil || !removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	removed, err = DeleteCredential(root, name)
	if err != nil || removed {
		t.Fatalf("second removed=%v err=%v", removed, err)
	}
	if resolution, err := ResolveSecret(root, name); err != nil || resolution.Source != "missing" {
		t.Fatalf("deleted credential still resolves: %+v err=%v", resolution, err)
	}
}

func TestCredentialStoreRejectsCorruptionAndUnsafeKey(t *testing.T) {
	setup := func(t *testing.T) (string, string) {
		t.Helper()
		root := t.TempDir()
		name := "CTFAGENT_TEST_CORRUPT_CREDENTIAL_" + strings.ReplaceAll(t.Name(), "/", "_")
		t.Setenv(name, "")
		if err := SetCredential(root, name, "corruption-test-secret"); err != nil {
			t.Fatal(err)
		}
		return root, name
	}
	t.Run("trailing JSON", func(t *testing.T) {
		root, name := setup(t)
		path := filepath.Join(root, "config", "private", "credentials.enc")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, []byte("\n{}")...), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveSecret(root, name); err == nil {
			t.Fatal("credential envelope with trailing JSON was accepted")
		}
	})
	t.Run("tampered ciphertext", func(t *testing.T) {
		root, name := setup(t)
		path := filepath.Join(root, "config", "private", "credentials.enc")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var envelope credentialEnvelope
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		envelope.Ciphertext[0] ^= 1
		raw, err = json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveSecret(root, name); err == nil {
			t.Fatal("tampered encrypted credential was accepted")
		}
	})
	if runtime.GOOS != "windows" {
		t.Run("key permissions", func(t *testing.T) {
			root, name := setup(t)
			path := filepath.Join(root, "config", "private", "credentials.key")
			if err := os.Chmod(path, 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := ResolveSecret(root, name); err == nil || !strings.Contains(err.Error(), "0600") {
				t.Fatalf("unsafe key permissions were accepted: %v", err)
			}
		})
	}
}

func mcpCredentialTestServer(t *testing.T) (*httptest.Server, <-chan string) {
	t.Helper()
	seen := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     int
			Method string
		}
		if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
			t.Error(err)
			return
		}
		if rpc.Method != "initialize" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		seen <- r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc.ID,
			"result": map[string]string{"protocolVersion": "2025-06-18"},
		})
	}))
	return server, seen
}

func TestConfiguredCredentialsFallbackToEncryptedStore(t *testing.T) {
	server, seen := mcpCredentialTestServer(t)
	defer server.Close()
	root := t.TempDir()
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{
		"provider": "CTFAGENT_TEST_PROVIDER_CONFIG_KEY",
		"search":   "CTFAGENT_TEST_SEARCH_CONFIG_KEY",
		"mcp":      "CTFAGENT_TEST_MCP_CONFIG_TOKEN",
		"api":      "CTFAGENT_TEST_API_CONFIG_TOKEN",
		"sdk":      "CTFAGENT_TEST_SDK_CONFIG_TOKEN",
	}
	for _, name := range names {
		t.Setenv(name, "")
	}
	cfg, err = Update(cfg, "providers", func(next *Config) error {
		next.Providers["stored"] = Provider{Label: "Stored", Protocol: "openai", BaseURL: "https://provider.example/v1", APIKeyEnv: names["provider"]}
		return nil
	})
	checkSettingsTestError(t, err)
	cfg, err = Update(cfg, "search", func(next *Config) error {
		next.Search.APIKeyEnv = names["search"]
		return nil
	})
	checkSettingsTestError(t, err)
	cfg, err = Update(cfg, "mcp", func(next *Config) error {
		next.Servers["stored"] = contest.Config{URL: server.URL, TokenEnv: names["mcp"]}
		return nil
	})
	checkSettingsTestError(t, err)
	cfg, err = Update(cfg, "api", func(next *Config) error {
		next.APIs["stored"] = APIConfig{Endpoint: "https://api.example", TokenEnv: names["api"]}
		return nil
	})
	checkSettingsTestError(t, err)
	cfg, err = Update(cfg, "sdk", func(next *Config) error {
		next.SDKs["stored"] = SDKConfig{Python: "python3", Endpoint: "https://sdk.example", TokenEnv: names["sdk"]}
		return nil
	})
	checkSettingsTestError(t, err)
	values := map[string]string{
		"provider": "provider-encrypted-fixture",
		"search":   "search-encrypted-fixture",
		"mcp":      "mcp-encrypted-fixture",
		"api":      "api-encrypted-fixture",
		"sdk":      "sdk-encrypted-fixture",
	}
	for field, name := range names {
		if err := SetCredential(root, name, values[field]); err != nil {
			t.Fatal(err)
		}
	}

	if key, err := cfg.ProviderKey("stored"); err != nil || key != values["provider"] {
		t.Fatalf("provider key=%q err=%v", key, err)
	}
	if search, err := cfg.DeepSeekSearchKey(); err != nil || search.Value != values["search"] || search.Source != "config" {
		t.Fatalf("search=%+v err=%v", search, err)
	}
	for _, key := range []string{"api:stored", "sdk:stored"} {
		resolved, err := cfg.ResolvePlatform(key)
		if err != nil || resolved.Token != values[strings.Split(key, ":")[0]] {
			t.Fatalf("%s resolved=%+v err=%v", key, resolved, err)
		}
	}
	if has, err := cfg.HasContestToken("stored"); err != nil || !has {
		t.Fatalf("MCP credential not found: has=%v err=%v", has, err)
	}
	client, err := cfg.OpenContest(t.Context(), "stored")
	if err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != "Bearer "+values["mcp"] {
		t.Fatalf("MCP Authorization=%q", got)
	}
	client.Close()

	publicFiles, err := filepath.Glob(filepath.Join(root, "config", "*.toml"))
	if err != nil || len(publicFiles) == 0 {
		t.Fatalf("public config files=%v err=%v", publicFiles, err)
	}
	for _, path := range publicFiles {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range values {
			if strings.Contains(string(raw), value) {
				t.Fatalf("%s contains a plaintext credential", path)
			}
		}
	}
}

func checkSettingsTestError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestContestCustomHeaderFallsBackToEncryptedStore(t *testing.T) {
	server, seen := mcpCredentialTestServer(t)
	defer server.Close()
	root := t.TempDir()
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	const name = "CTFAGENT_TEST_CUSTOM_MCP_HEADER"
	t.Setenv(name, "")
	cfg, err = Update(cfg, "mcp", func(next *Config) error {
		next.Servers["header"] = contest.Config{
			URL: server.URL, Headers: map[string]string{"Authorization": "Bearer ${" + name + "}"},
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := SetCredential(root, name, "encrypted-header-secret"); err != nil {
		t.Fatal(err)
	}
	client, err := cfg.OpenContest(t.Context(), "header")
	if err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != "Bearer encrypted-header-secret" {
		t.Fatalf("MCP Authorization=%q", got)
	}
	client.Close()
}

func TestContestStdioHeaderSecretUsesEncryptedStore(t *testing.T) {
	const (
		name = "CTFAGENT_TEST_STDIO_MCP_SECRET"
	)
	t.Setenv(stdioCredentialHelperMarker, "1")
	t.Setenv(name, "")
	root := t.TempDir()
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "mcp", func(next *Config) error {
		next.Servers["stdio"] = contest.Config{
			Command: os.Args[0], Headers: map[string]string{"Authorization": "Bearer ${" + name + "}"},
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := SetCredential(root, name, "stdio-encrypted-secret"); err != nil {
		t.Fatal(err)
	}
	client, err := cfg.OpenContest(t.Context(), "stdio")
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
}

func runContestStdioCredentialHelper() int {
	const name = "CTFAGENT_TEST_STDIO_MCP_SECRET"
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var rpc struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &rpc); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		switch rpc.Method {
		case "initialize":
			if got := os.Getenv(name); got != "stdio-encrypted-secret" {
				code := -32002
				if got == "" {
					code = -32001
				}
				_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"error": map[string]int{"code": code},
				})
				return 0
			}
			if err := json.NewEncoder(os.Stdout).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]string{"protocolVersion": "2025-06-18"},
			}); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		case "notifications/initialized":
			return 0
		}
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 2
}
