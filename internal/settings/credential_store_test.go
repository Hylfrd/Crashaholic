package settings

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/contest"
)

func TestCredentialStoreUsesPlaintextLocalConfig(t *testing.T) {
	root := t.TempDir()
	const (
		name   = "CTFAGENT_TEST_PLAINTEXT_CREDENTIAL"
		secret = "plaintext-config-secret-fixture"
	)
	t.Setenv(name, "")
	if err := SetCredential(root, name, " Bearer "+secret+" "); err != nil {
		t.Fatal(err)
	}
	resolution, err := ResolveSecret(root, name)
	if err != nil || resolution.Source != "config" || resolution.Value != secret {
		t.Fatalf("resolution=%+v err=%v", resolution, err)
	}
	path := filepath.Join(root, "config", "credentials.toml")
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), name) || !strings.Contains(string(raw), secret) {
		t.Fatalf("local credential config is missing plaintext fallback: %s err=%v", raw, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("credential config mode=%o err=%v", info.Mode().Perm(), err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "config", "private", "credentials.enc")); !os.IsNotExist(err) {
		t.Fatalf("new writes must not create encrypted storage: %v", err)
	}
	t.Setenv(name, " \t ")
	if resolution, err = ResolveSecret(root, name); err != nil || resolution.Source != "config" {
		t.Fatalf("blank environment must use config: %+v err=%v", resolution, err)
	}
	t.Setenv(name, "environment-overrides-config")
	if resolution, err = ResolveSecret(root, name); err != nil || resolution.Source != "env" || resolution.Value != "environment-overrides-config" {
		t.Fatalf("environment must take priority: %+v err=%v", resolution, err)
	}
}

func TestCredentialStoreDeleteAndStatusesDoNotExposeValues(t *testing.T) {
	root := t.TempDir()
	name := "CTFAGENT_TEST_STATUS_CREDENTIAL"
	t.Setenv(name, "")
	secret := "status-secret-that-must-not-be-marshaled"
	if err := SetCredential(root, name, secret); err != nil {
		t.Fatal(err)
	}
	statuses, err := CredentialStatuses(root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(statuses)
	if err != nil || strings.Contains(string(raw), secret) {
		t.Fatalf("status output exposed a credential: %s err=%v", raw, err)
	}
	removed, err := DeleteCredential(root, name)
	if err != nil || !removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	if resolution, err := ResolveSecret(root, name); err != nil || resolution.Source != "missing" {
		t.Fatalf("deleted credential still resolves: %+v err=%v", resolution, err)
	}
}

func TestCredentialStoreRejectsMalformedLocalConfig(t *testing.T) {
	root := t.TempDir()
	name := "CTFAGENT_TEST_BROKEN_CREDENTIAL"
	t.Setenv(name, "")
	if err := SetCredential(root, name, "fixture"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "config", "credentials.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, []byte("\n[broken")...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveSecret(root, name); err == nil {
		t.Fatal("malformed local credential config was accepted")
	}
}

func TestLegacyEncryptedCredentialStoreMigratesToPlaintextConfig(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(root, "config", "private")
	if err := os.MkdirAll(private, 0700); err != nil {
		t.Fatal(err)
	}
	const (
		name   = "CTFAGENT_TEST_LEGACY_CREDENTIAL"
		secret = "legacy-encrypted-fixture"
	)
	t.Setenv(name, "")
	key := make([]byte, legacyCredentialKeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	plain, _ := json.Marshal(map[string]string{name: secret})
	raw, _ := json.Marshal(legacyCredentialEnvelope{
		Version: legacyCredentialVersion, Nonce: nonce,
		Ciphertext: aead.Seal(nil, nonce, plain, []byte("ctfagent-credentials-v1")),
	})
	cipherPath := filepath.Join(private, "credentials.enc")
	if err := os.WriteFile(cipherPath, append(append([]byte(nil), raw...), []byte("\n{}")...), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(private, "credentials.key"), key, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveSecret(root, name); err == nil {
		t.Fatal("legacy encrypted store with trailing JSON was accepted")
	}
	if err := os.WriteFile(cipherPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	resolution, err := ResolveSecret(root, name)
	if err != nil || resolution.Value != secret || resolution.Source != "config" {
		t.Fatalf("migrated resolution=%+v err=%v", resolution, err)
	}
	plaintext, err := os.ReadFile(filepath.Join(root, "config", "credentials.toml"))
	if err != nil || !strings.Contains(string(plaintext), secret) {
		t.Fatalf("migration did not create plaintext config: %s err=%v", plaintext, err)
	}
	if _, err := os.Stat(filepath.Join(private, "credentials.enc")); !os.IsNotExist(err) {
		t.Fatalf("legacy ciphertext was not removed: %v", err)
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

func TestProfilesResolveAddressAndTokenFromEnvironmentThenConfig(t *testing.T) {
	server, seen := mcpCredentialTestServer(t)
	defer server.Close()
	root := t.TempDir()
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{
		"CTFAGENT_TEST_PROVIDER_BASE_URL",
		"CTFAGENT_TEST_PROVIDER_TOKEN",
		"CTFAGENT_TEST_MCP_BASE_URL",
		"CTFAGENT_TEST_MCP_TOKEN",
		"CTFAGENT_TEST_API_BASE_URL",
		"CTFAGENT_TEST_API_TOKEN",
	}
	for _, name := range names {
		t.Setenv(name, "")
	}
	cfg, err = Update(cfg, "providers", func(next *Config) error {
		next.Providers["fixture"] = Provider{
			Label: "Fixture", Protocol: "openai", BaseURL: "https://provider-config.example/v1",
			BaseURLEnv: names[0], APIKey: "provider-config-token", APIKeyEnv: names[1],
		}
		return nil
	})
	checkSettingsTestError(t, err)
	cfg, err = Update(cfg, "mcp", func(next *Config) error {
		next.Servers["fixture"] = contest.Config{
			URL: server.URL, URLEnv: names[2], Token: "mcp-config-token", TokenEnv: names[3],
		}
		return nil
	})
	checkSettingsTestError(t, err)
	cfg, err = Update(cfg, "api", func(next *Config) error {
		next.APIs["fixture"] = APIConfig{
			Endpoint: "https://api-config.example", EndpointEnv: names[4],
			Token: "api-config-token", TokenEnv: names[5],
		}
		return nil
	})
	checkSettingsTestError(t, err)

	providerURL, err := cfg.ProviderBaseURL("fixture")
	if err != nil || providerURL.Source != "config" || providerURL.Value != "https://provider-config.example/v1" {
		t.Fatalf("provider config address=%+v err=%v", providerURL, err)
	}
	providerToken, err := cfg.ProviderKeyResolution("fixture")
	if err != nil || providerToken.Source != "config" || providerToken.Value != "provider-config-token" {
		t.Fatalf("provider config token=%+v err=%v", providerToken, err)
	}
	t.Setenv(names[0], "https://provider-env.example/v1")
	t.Setenv(names[1], "provider-env-token")
	providerURL, _ = cfg.ProviderBaseURL("fixture")
	providerToken, _ = cfg.ProviderKeyResolution("fixture")
	if providerURL.Source != "env" || providerURL.Value != "https://provider-env.example/v1" ||
		providerToken.Source != "env" || providerToken.Value != "provider-env-token" {
		t.Fatalf("provider environment priority url=%+v token=%+v", providerURL, providerToken)
	}
	t.Setenv(names[0], "")
	t.Setenv(names[1], "")

	mcpURL, err := cfg.ContestURLResolution("fixture")
	if err != nil || mcpURL.Source != "config" || mcpURL.Value != server.URL {
		t.Fatalf("MCP config address=%+v err=%v", mcpURL, err)
	}
	client, err := cfg.OpenContest(t.Context(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != "Bearer mcp-config-token" {
		t.Fatalf("MCP Authorization=%q", got)
	}
	client.Close()

	platform, err := cfg.ResolvePlatform("api:fixture")
	if err != nil || platform.Endpoint != "https://api-config.example" || platform.Token != "api-config-token" {
		t.Fatalf("API config resolution=%+v err=%v", platform, err)
	}
	t.Setenv(names[4], "https://api-env.example")
	t.Setenv(names[5], "api-env-token")
	platform, err = cfg.ResolvePlatform("api:fixture")
	if err != nil || platform.Endpoint != "https://api-env.example" || platform.Token != "api-env-token" {
		t.Fatalf("API environment resolution=%+v err=%v", platform, err)
	}

	for _, name := range []string{"providers.toml", "mcp.toml", "api.toml"} {
		raw, err := os.ReadFile(filepath.Join(root, "config", name))
		if err != nil || !strings.Contains(string(raw), "config-token") {
			t.Fatalf("%s must persist local fallback token in config: %s err=%v", name, raw, err)
		}
	}
}

func TestNewProfilesPersistDefaultAddressAndTokenVariableNames(t *testing.T) {
	root := t.TempDir()
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "providers", func(next *Config) error {
		next.Providers["provider-one"] = Provider{Protocol: "openai", BaseURL: "https://provider.example/v1"}
		return nil
	})
	checkSettingsTestError(t, err)
	cfg, err = Update(cfg, "mcp", func(next *Config) error {
		next.Servers["mcp-one"] = contest.Config{URL: "https://mcp.example/mcp"}
		return nil
	})
	checkSettingsTestError(t, err)
	cfg, err = Update(cfg, "api", func(next *Config) error {
		next.APIs["api-one"] = APIConfig{Endpoint: "https://api.example"}
		return nil
	})
	checkSettingsTestError(t, err)
	loaded, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if p := loaded.Providers["provider-one"]; p.BaseURLEnv != DefaultProviderBaseURLEnv("provider-one") || p.APIKeyEnv != DefaultProviderKeyEnv("provider-one") {
		t.Fatalf("provider defaults=%+v", p)
	}
	if server := loaded.Servers["mcp-one"]; server.URLEnv != DefaultMCPBaseURLEnv("mcp-one") || server.TokenEnv != DefaultMCPTokenEnv("mcp-one") {
		t.Fatalf("MCP defaults=%+v", server)
	}
	if profile := loaded.APIs["api-one"]; profile.EndpointEnv != DefaultAPIBaseURLEnv("api-one") || profile.TokenEnv != DefaultAPITokenEnv("api-one") {
		t.Fatalf("API defaults=%+v", profile)
	}
}

func checkSettingsTestError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
