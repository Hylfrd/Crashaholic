package service

import (
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestBenchmarkRuntimeUsesPersistentConfigurationFirst(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const base = "https://benchmark.example"
	cfg, err = settings.Update(cfg, "benchmark", func(c *settings.Config) error {
		c.Benchmark.BaseURL = base
		c.Benchmark.Deadline = "2026-12-31T23:59:59+08:00"
		c.Benchmark.MaxEnvironments = 2
		c.Benchmark.MaxSolvers = 6
		c.Benchmark.PollSeconds = 35
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = settings.SetBenchmarkToken(cfg.Root, base, "saved-token"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(benchmarkBaseEnv, "https://environment.invalid")
	t.Setenv(benchmarkTokenEnv, "environment-token")
	t.Setenv(autoDeadlineEnv, "2030-01-01T00:00:00Z")
	got, err := resolveBenchmarkRuntimeConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	wantDeadline, _ := time.Parse(time.RFC3339, "2026-12-31T23:59:59+08:00")
	if got.BaseURL != base || got.Token != "saved-token" || !got.Deadline.Equal(wantDeadline) ||
		got.MaxEnvironments != 2 || got.MaxSolvers != 6 || got.PollInterval != 35*time.Second {
		t.Fatalf("runtime config = %+v", got)
	}
}

func TestBenchmarkRuntimeFallsBackToEnvironment(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(benchmarkBaseEnv, "https://environment.example/")
	t.Setenv(benchmarkTokenEnv, "environment-token")
	t.Setenv(autoDeadlineEnv, "2030-01-01T00:00:00Z")
	got, err := resolveBenchmarkRuntimeConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.BaseURL != "https://environment.example" || got.Token != "environment-token" ||
		got.MaxEnvironments != 3 || got.MaxSolvers != 4 || got.PollInterval != 20*time.Second {
		t.Fatalf("fallback config = %+v", got)
	}
}
