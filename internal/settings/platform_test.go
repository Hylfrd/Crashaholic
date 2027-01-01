package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/contest"
)

func TestAPIConfigResolvesTokenFromEnvironment(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "api", func(next *Config) error {
		next.APIs["bench"] = APIConfig{Endpoint: " https://benchmark.example/ ", TokenEnv: "BENCHMARK_TOKEN"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.APIs["bench"].Endpoint; got != "https://benchmark.example" {
		t.Fatalf("normalized endpoint=%q", got)
	}
	if !cfg.PlatformExists("api:bench") {
		t.Fatal("API profile missing from platform catalog")
	}
	t.Setenv("BENCHMARK_TOKEN", "benchmark-token")
	loaded, err := Load(cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := loaded.ResolvePlatform("api:bench")
	if err != nil || resolved.Token != "benchmark-token" {
		t.Fatalf("resolved API=%+v err=%v", resolved, err)
	}
	data, err := os.ReadFile(filepath.Join(cfg.Root, "config", "api.toml"))
	if err != nil || strings.Contains(string(data), "benchmark-token") || !strings.Contains(string(data), "BENCHMARK_TOKEN") {
		t.Fatalf("api.toml must contain only the environment name: %v %q", err, data)
	}
}

func TestSDKConfigDefaultsPythonAndPersistsVPNChoice(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "sdk", func(next *Config) error {
		next.SDKs["local"] = SDKConfig{Endpoint: "https://benchmark.example"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.SDKs["local"].Python; got != "python3" {
		t.Fatalf("default Python=%q", got)
	}
	cfg, err = Update(cfg, "sdk", func(next *Config) error {
		profile := next.SDKs["local"]
		profile.Python = "python3.12"
		profile.SkipVPNCheck = true
		next.SDKs["local"] = profile
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	if profile := loaded.SDKs["local"]; profile.Python != "python3.12" || !profile.SkipVPNCheck {
		t.Fatalf("SDK profile=%+v", profile)
	}
}

func TestPlatformCatalogsStayDistinctAndValidateEndpoints(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "mcp", func(next *Config) error {
		next.Servers["shared"] = contest.Config{URL: "https://mcp.example/mcp"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "api", func(next *Config) error {
		next.APIs["shared"] = APIConfig{Endpoint: "https://api.example"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "sdk", func(next *Config) error {
		next.SDKs["shared"] = SDKConfig{Python: "python3", Endpoint: "https://sdk.example"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	keys := cfg.PlatformKeys()
	for _, want := range []string{"shared", "api:shared", "sdk:shared"} {
		found := false
		for _, key := range keys {
			found = found || key == want
		}
		if !found {
			t.Fatalf("platform keys %v missing %q", keys, want)
		}
	}
	for _, bad := range []APIConfig{
		{Endpoint: "http://api.example"},
		{Endpoint: "https://user:pass@api.example"},
		{Endpoint: "https://api.example?token=x"},
	} {
		bad := bad
		if _, err := Update(cfg, "api", func(next *Config) error {
			next.APIs["bad"] = bad
			return nil
		}); err == nil {
			t.Fatalf("unsafe API endpoint accepted: %+v", bad)
		}
	}
}

func TestPythonPlatformDoesNotRequireHTTPEndpoint(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Update(cfg, "sdk", func(next *Config) error {
		next.SDKs["local"] = SDKConfig{Python: "python3"}
		return nil
	})
	if err != nil {
		t.Fatalf("endpoint should be optional for the generic Python transport: %v", err)
	}
	resolved, err := cfg.ResolvePlatform("sdk:local")
	if err != nil || resolved.Endpoint != "" || resolved.Python != "python3" {
		t.Fatalf("resolved=%+v err=%v", resolved, err)
	}
}
