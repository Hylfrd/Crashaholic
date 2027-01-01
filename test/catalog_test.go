package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func fetchCatalog(t *testing.T, p settings.Provider, key string) ([]string, error) {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	check(t, err)
	p.APIKeyEnv = "CTF_TEST_CATALOG_KEY"
	cfg.Providers["fixture"] = p
	t.Setenv(p.APIKeyEnv, key)
	return cfg.FetchModels(t.Context(), "fixture")
}

func TestModelCatalog(t *testing.T) {
	for _, tc := range []struct{ protocol, endpoint string }{
		{"openai", "/v1/chat/completions"}, {"openai-responses", "/v1/responses"}, {"anthropic", "/v1/messages"},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/proxy/v1/models" {
					t.Error("wrong endpoint")
				}
				if tc.protocol == "anthropic" {
					if r.Header.Get("x-api-key") != "catalog-secret" || r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("Authorization") != "" {
						t.Error("wrong Anthropic authentication")
					}
				} else if r.Header.Get("Authorization") != "Bearer catalog-secret" || r.Header.Get("x-api-key") != "" {
					t.Error("wrong bearer authentication")
				}
				switch r.URL.Query().Get("after_id") {
				case "":
					fmt.Fprint(w, `{"data":[{"id":"z"},{"id":"m"}],"has_more":true,"last_id":"page+1/2"}`)
				case "page+1/2":
					fmt.Fprint(w, `{"data":[{"id":"m"},{"id":"a"},{"id":"catalog-secret"}]}`)
				default:
					t.Error("bad cursor")
				}
			}))
			defer server.Close()
			p := settings.Provider{Protocol: tc.protocol, BaseURL: server.URL + "/proxy" + tc.endpoint}
			ids, e := fetchCatalog(t, p, "catalog-secret")
			if e != nil || !slices.Equal(ids, []string{"a", "catalog-secret", "m", "z"}) {
				t.Fatalf("wrong catalog or error: %v", e)
			}
		})
	}
}

func TestCatalogKeylessAndBadCursor(t *testing.T) {
	var n atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected auth")
		}
		n.Add(1)
		fmt.Fprint(w, `{"data":[{"id":"x"}],"has_more":true}`)
	}))
	defer server.Close()
	ids, e := fetchCatalog(t, settings.Provider{Protocol: "openai", BaseURL: server.URL}, "")
	if e == nil || ids != nil || n.Load() != 2 {
		t.Fatal("repeating cursor did not fail closed")
	}
}

func TestCheckModelRequiresToolRoundTrip(t *testing.T) {
	var noTools atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) == 0 {
			t.Error("wrong test request")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		last := body.Messages[len(body.Messages)-1]
		if noTools.Load() {
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
			return
		}
		if last.Role != "tool" {
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"p","type":"function","function":{"name":"connection_probe","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
			return
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, last.Content)
	}))
	defer srv.Close()
	cfg := agent.ConfigFrom("openai", "fixture", srv.URL+"/v1", "catalog-secret", "")
	cfg.Stream = false
	if _, e := settings.CheckModel(t.Context(), cfg); e != nil {
		t.Fatal(e)
	}
	noTools.Store(true)
	if _, e := settings.CheckModel(t.Context(), cfg); e == nil {
		t.Fatal("plain text accepted without a tool round trip")
	}
}

func TestProviderCredentialPrefersEnvironmentAndIgnoresLegacyFiles(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	check(t, err)
	const envName = "CTF_TEST_PROVIDER_KEY"
	cfg, err = settings.Update(cfg, "providers", func(next *settings.Config) error {
		next.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "https://example.invalid/v1", APIKeyEnv: envName}
		return nil
	})
	check(t, err)
	t.Setenv(envName, "fixture-first")
	if key, err := cfg.ProviderKey("fixture"); err != nil || key != "fixture-first" {
		t.Fatalf("environment key=%q err=%v", key, err)
	}
	t.Setenv(envName, "fixture-second")
	if key, err := cfg.ProviderKey("fixture"); err != nil || key != "fixture-second" {
		t.Fatalf("updated environment key=%q err=%v", key, err)
	}
	t.Setenv(envName, "")
	if key, err := cfg.ProviderKey("fixture"); err != nil || key != "" {
		t.Fatalf("unset environment key=%q err=%v", key, err)
	}
	// Legacy private files are ignored rather than silently taking precedence.
	privateDir := filepath.Join(root, "config", "private")
	check(t, os.MkdirAll(privateDir, 0700))
	legacy := `{"id":"fixture","endpoint":"openai|https://example.invalid/v1","key":"legacy-secret"}`
	check(t, os.WriteFile(filepath.Join(privateDir, "provider-fixture.json"), []byte(legacy), 0600))
	if key, err := cfg.ProviderKey("fixture"); err != nil || key != "" {
		t.Fatalf("legacy private credential was read: key=%q err=%v", key, err)
	}
	check(t, settings.SetCredential(root, envName, "encrypted-fallback"))
	if key, err := cfg.ProviderKey("fixture"); err != nil || key != "encrypted-fallback" {
		t.Fatalf("encrypted fallback key=%q err=%v", key, err)
	}
	t.Setenv(envName, "environment-override")
	if key, err := cfg.ProviderKey("fixture"); err != nil || key != "environment-override" {
		t.Fatalf("environment priority key=%q err=%v", key, err)
	}
	if _, err := settings.Update(cfg, "providers", func(next *settings.Config) error {
		provider := next.Providers["fixture"]
		provider.APIKeyEnv = "bad-name"
		next.Providers["fixture"] = provider
		return nil
	}); err == nil {
		t.Fatal("invalid environment variable name accepted")
	}
}

func TestRuntimeProxyForCatalogAndModels(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "fixture.invalid" || r.URL.Path != "/v1/models" {
			t.Errorf("unexpected proxy request %s %s", r.URL.Host, r.URL.Path)
		}
		fmt.Fprint(w, `{"data":[{"id":"model"}]}`)
	}))
	defer proxy.Close()
	cfg := fixtureConfig(t)
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://fixture.invalid/v1"}
	cfg.Limits.Proxy = proxy.URL
	profile, err := cfg.Model("solver")
	check(t, err)
	if profile.Proxy != proxy.URL || profile.ThinkingType != "enabled" || profile.ReasoningEffort != "max" {
		t.Fatal("proxy or default model effort missing")
	}
	ids, err := cfg.FetchModels(t.Context(), "fixture")
	check(t, err)
	if len(ids) != 1 || ids[0] != "model" {
		t.Fatal("model directory did not use the configured proxy")
	}
}
