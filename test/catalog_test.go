package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/settings"
)

func fetchCatalog(t *testing.T, p settings.Provider, key string) ([]string, error) {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	check(t, err)
	cfg.Providers["fixture"] = p
	if key != "" {
		check(t, settings.SaveCredential(cfg.Root, "fixture", p.Endpoint(), key))
	}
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
			if e != nil || !slices.Equal(ids, []string{"a", "m", "z"}) {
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

func TestProviderNoRedirect(t *testing.T) {
	var received atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received.Store(true) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", target.URL)
		w.WriteHeader(307)
		fmt.Fprint(w, "catalog-secret")
	}))
	defer redirect.Close()
	_, catalogErr := fetchCatalog(t, settings.Provider{Protocol: "anthropic", BaseURL: redirect.URL}, "catalog-secret")
	cfg := agent.ConfigFrom("anthropic", "fixture", redirect.URL, "catalog-secret", "")
	cfg.Stream = false
	_, checkErr := settings.CheckModel(t.Context(), cfg)
	for _, e := range []error{catalogErr, checkErr} {
		if e == nil || strings.Contains(e.Error(), "catalog-secret") || received.Load() {
			t.Fatal("must reject redirects without disclosing provider credentials")
		}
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

func TestProviderCredentialLifecycle(t *testing.T) {
	root := t.TempDir()
	const endpoint = "openai|https://example.invalid/v1"
	const id = "lab_1-proxy"
	wantKey := func(want string) {
		t.Helper()
		key, err := settings.ReadCredential(root, id, endpoint)
		if err != nil || key != want {
			t.Fatalf("unexpected stored key, error %v", err)
		}
	}
	wantKey("")
	for _, v := range []string{"fixture-first", "fixture-second"} {
		if err := settings.SaveCredential(root, id, endpoint, v); err != nil {
			t.Fatal(err)
		}
		wantKey(v)
	}
	dir := filepath.Join(root, "config", "private")
	names, err := os.ReadDir(dir)
	if err != nil || len(names) != 1 {
		t.Fatalf("expected a single private file, error %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := names[0].Info()
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("incorrect credential permissions")
		}
	}
	for _, other := range []string{"openai|https://example.invalid/v2", "anthropic|https://example.invalid/v1"} {
		key, err := settings.ReadCredential(root, id, other)
		if err == nil || key != "" || strings.Contains(err.Error(), "fixture-") {
			t.Fatal("credential failed to stay bound to the endpoint")
		}
	}
	for _, bad := range []string{"", " fixture", "fixture\n", "fixture\r\nInjected: x", "fixture\x00", "fixture\x7f"} {
		if err := settings.SaveCredential(root, id, endpoint, bad); err == nil || strings.Contains(err.Error(), "fixture") {
			t.Fatal("invalid API key was accepted or leaked")
		}
	}
	wantKey("fixture-second")
	if err := os.WriteFile(filepath.Join(dir, names[0].Name()), []byte("{fixture-damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if key, err := settings.ReadCredential(root, id, endpoint); key != "" || err == nil || strings.Contains(err.Error(), "fixture") {
		t.Fatal("invalid private file was accepted or echoed")
	}
	for range 2 {
		if err := settings.DeleteCredential(root, id); err != nil {
			t.Fatal(err)
		}
	}
	wantKey("")
}

func TestCredentialPathGuard(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"", "A", "1x", "../other", "lab/path", `a\path`, "a:other", strings.Repeat("a", 65)} {
		if err := settings.SaveCredential(root, id, "endpoint", "fixture"); err == nil {
			t.Errorf("accepted invalid id %q", id)
		}
		if key, err := settings.ReadCredential(root, id, "endpoint"); err == nil || key != "" {
			t.Errorf("read allowed for invalid id %q", id)
		}
		if err := settings.DeleteCredential(root, id); err == nil {
			t.Errorf("delete allowed for invalid id %q", id)
		}
	}
	t.Run("private symlink", func(t *testing.T) {
		if err := os.Mkdir(filepath.Join(root, "config"), 0700); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "config", "private")); err != nil {
			t.Skipf("directory links unavailable: %v", err)
		}
		if err := settings.SaveCredential(root, "demo", "endpoint", "fixture"); err == nil {
			t.Fatal("followed a linked credential directory")
		}
		if files, err := os.ReadDir(outside); err != nil || len(files) != 0 {
			t.Fatal("unexpected file outside private directory")
		}
	})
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
