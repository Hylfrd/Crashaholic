package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func bootstrapTestRuntime(t *testing.T, endpoint string) *Engine {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const apiID = "tsecbench"
	cfg, err = settings.Update(cfg, "api", func(next *settings.Config) error {
		next.APIs[apiID] = settings.APIConfig{
			Endpoint: endpoint, Token: "fixture-benchmark-token",
			EndpointEnv: "CTF_TEST_BOOTSTRAP_BASE_URL", TokenEnv: "BENCHMARK_TOKEN",
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CTF_TEST_BOOTSTRAP_BASE_URL", "")
	t.Setenv("BENCHMARK_TOKEN", "")
	p, err := project.Create(cfg.Root, "bootstrap", "auto")
	if err != nil {
		t.Fatal(err)
	}
	r, err := OpenPaused(t.Context(), p, cfg, nil)
	if err != nil {
		_ = p.Close()
		t.Fatal(err)
	}
	r.platformHealthProbe = func(context.Context, *http.Client) error { return nil }
	t.Cleanup(func() {
		r.Close()
		_ = p.Close()
	})
	return r
}

func TestAutoDiscoversTSecBenchProfileAndCapacity(t *testing.T) {
	var auth atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		auth.Store(request.Header.Get("BENCHMARK_TOKEN"))
		if request.URL.Path != "/openapi.json" {
			http.NotFound(w, request)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"info": map[string]any{"title": "TSecBench API"},
			"paths": map[string]any{
				"/openapi/v1/challenges":        map[string]any{},
				"/openapi/v1/challenges/start":  map[string]any{},
				"/openapi/v1/challenges/hint":   map[string]any{},
				"/openapi/v1/challenges/submit": map[string]any{},
				"/openapi/v1/challenges/close":  map[string]any{},
			},
		})
	}))
	defer server.Close()
	r := bootstrapTestRuntime(t, server.URL)
	discovered, err := r.ensureDiscoveredAPIPlatform(t.Context(), "api:tsecbench")
	if err != nil || !discovered {
		t.Fatalf("discovered=%v err=%v", discovered, err)
	}
	if got, _ := auth.Load().(string); got != "fixture-benchmark-token" {
		t.Fatalf("probe authentication header=%q", got)
	}
	profile, ok, err := r.platformProfile("api:tsecbench")
	if err != nil || !ok {
		t.Fatalf("profile ok=%v err=%v", ok, err)
	}
	if profile.Title != "TSecBench" || profile.Auth == nil || profile.Auth.Name != "BENCHMARK_TOKEN" ||
		len(profile.Tools) != 5 || profile.Bindings.Snapshot == nil ||
		profile.Bindings.Snapshot.Method != "list_challenges" || profile.Bindings.Submission == nil ||
		profile.Bindings.Submission.Method != "submit_challenge_flag" {
		t.Fatalf("discovered profile=%+v", profile)
	}
	capacity, lease, err := r.EnvironmentPolicy()
	if err != nil || capacity != tsecBenchCapacity || lease != 0 {
		t.Fatalf("capacity=%d lease=%d err=%v", capacity, lease, err)
	}
}

func TestDiscoveryPreservesExplicitCapacity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/openapi.json" {
			_ = json.NewEncoder(w).Encode(map[string]any{"paths": map[string]any{
				"/openapi/v1/challenges":        map[string]any{},
				"/openapi/v1/challenges/start":  map[string]any{},
				"/openapi/v1/challenges/hint":   map[string]any{},
				"/openapi/v1/challenges/submit": map[string]any{},
				"/openapi/v1/challenges/close":  map[string]any{},
			}})
			return
		}
		http.NotFound(w, request)
	}))
	defer server.Close()
	r := bootstrapTestRuntime(t, server.URL)
	if err := r.ConfigureEnvironmentPolicy(7, 1234); err != nil {
		t.Fatal(err)
	}
	if discovered, err := r.ensureDiscoveredAPIPlatform(t.Context(), "api:tsecbench"); err != nil || !discovered {
		t.Fatalf("discovered=%v err=%v", discovered, err)
	}
	capacity, lease, err := r.EnvironmentPolicy()
	if err != nil || capacity != 7 || lease != 1234 {
		t.Fatalf("explicit capacity was overwritten: capacity=%d lease=%d err=%v", capacity, lease, err)
	}
}

func TestDiscoveryStopsWhenVPNPreflightFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/openapi.json" {
			_ = json.NewEncoder(w).Encode(map[string]any{"paths": map[string]any{
				"/openapi/v1/challenges":        map[string]any{},
				"/openapi/v1/challenges/start":  map[string]any{},
				"/openapi/v1/challenges/hint":   map[string]any{},
				"/openapi/v1/challenges/submit": map[string]any{},
				"/openapi/v1/challenges/close":  map[string]any{},
			}})
			return
		}
		http.NotFound(w, request)
	}))
	defer server.Close()
	r := bootstrapTestRuntime(t, server.URL)
	r.platformHealthProbe = func(context.Context, *http.Client) error {
		return errors.New("VPN unavailable")
	}
	if discovered, err := r.ensureDiscoveredAPIPlatform(t.Context(), "api:tsecbench"); err == nil || discovered {
		t.Fatalf("discovered=%v err=%v", discovered, err)
	}
	if _, ok, err := r.platformProfile("api:tsecbench"); err != nil || ok {
		t.Fatalf("profile was saved despite failed VPN preflight: ok=%v err=%v", ok, err)
	}
	capacity, _, err := r.EnvironmentPolicy()
	if err != nil || capacity != 0 {
		t.Fatalf("capacity=%d err=%v", capacity, err)
	}
}

func TestTSecBenchProfilePassesValidationAndBindsSubmission(t *testing.T) {
	profile := tsecBenchProfile()
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _, err := parsePlatformProfile("api:tsecbench", raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Bindings.Submission == nil || parsed.Bindings.Submission.FlagPath != "/flag" ||
		!strings.EqualFold(parsed.Auth.Name, "BENCHMARK_TOKEN") {
		t.Fatalf("parsed profile=%+v", parsed)
	}
}
