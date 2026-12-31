package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBenchmarkSettingsPersistAndValidate(t *testing.T) {
	root := t.TempDir()
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.Benchmark, DefaultBenchmarkConfig(); got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	if _, err = os.Stat(filepath.Join(root, "config", "benchmark.toml")); err != nil {
		t.Fatalf("benchmark.toml was not initialized: %v", err)
	}
	next, err := Update(cfg, "benchmark", func(c *Config) error {
		c.Benchmark.BaseURL = " https://benchmark.example/api/ "
		c.Benchmark.Deadline = "2026-12-31T23:59:59+08:00"
		c.Benchmark.MaxEnvironments = 5
		c.Benchmark.MaxSolvers = 6
		c.Benchmark.DefaultCompletionRule = "all"
		c.Benchmark.DefaultHintLimit = 2
		c.Benchmark.PollSeconds = 45
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if next.Benchmark.BaseURL != "https://benchmark.example/api" || next.Benchmark.MaxEnvironments != 5 ||
		next.Benchmark.MaxSolvers != 6 || next.Benchmark.DefaultCompletionRule != "all" ||
		next.Benchmark.DefaultHintLimit != 2 || next.Benchmark.PollSeconds != 45 {
		t.Fatalf("updated benchmark = %+v", next.Benchmark)
	}
	loaded, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Benchmark != next.Benchmark {
		t.Fatalf("reloaded benchmark = %+v, want %+v", loaded.Benchmark, next.Benchmark)
	}
}

func TestBenchmarkSettingsRejectUnsafeOrInvalidValues(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Config){
		"provider":       func(c *Config) { c.Benchmark.Provider = "other" },
		"plain_http":     func(c *Config) { c.Benchmark.BaseURL = "http://benchmark.example" },
		"credential_url": func(c *Config) { c.Benchmark.BaseURL = "https://user:pass@benchmark.example" },
		"deadline":       func(c *Config) { c.Benchmark.Deadline = "tomorrow" },
		"environments":   func(c *Config) { c.Benchmark.MaxEnvironments = 21 },
		"solvers":        func(c *Config) { c.Benchmark.MaxSolvers = 0 },
		"rule":           func(c *Config) { c.Benchmark.DefaultCompletionRule = "first" },
		"hint":           func(c *Config) { c.Benchmark.DefaultHintLimit = -1 },
		"poll":           func(c *Config) { c.Benchmark.PollSeconds = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Update(cfg, "benchmark", func(c *Config) error { edit(c); return nil }); err == nil {
				t.Fatal("invalid benchmark configuration was accepted")
			}
		})
	}
}

func TestBenchmarkTokenIsSeparateAndBoundToBaseURL(t *testing.T) {
	root := t.TempDir()
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	base := "https://benchmark.example"
	if err = SetBenchmarkToken(root, base, "benchmark-secret"); err != nil {
		t.Fatal(err)
	}
	if token, err := ReadBenchmarkToken(root, base); err != nil || token != "benchmark-secret" {
		t.Fatalf("token = %q, err = %v", token, err)
	}
	if token, err := ReadBenchmarkToken(root, "https://other.example"); err == nil || token != "" {
		t.Fatalf("credential was not endpoint-bound: %q %v", token, err)
	}
	data, err := os.ReadFile(filepath.Join(root, "config", "benchmark.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "benchmark-secret") {
		t.Fatal("benchmark token leaked into shared TOML")
	}
	if _, err = Update(cfg, "benchmark", func(c *Config) error { c.Benchmark.BaseURL = base; return nil }); err != nil {
		t.Fatal(err)
	}
	if err = SetBenchmarkToken(root, base, ""); err != nil {
		t.Fatal(err)
	}
	if token, err := ReadBenchmarkToken(root, base); err != nil || token != "" {
		t.Fatalf("cleared token = %q, %v", token, err)
	}
}
