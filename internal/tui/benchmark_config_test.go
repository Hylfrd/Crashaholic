package tui

import (
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestBenchmarkSettingsFieldsAndCredential(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fields := benchmarkPreferences(cfg)
	wantLabels := []string{
		"Provider", "服务地址", "BENCHMARK_TOKEN", "截止时间", "环境并发上限",
		"Solver 并发上限", "默认 Flag 完成规则", "默认 Hint 上限", "快照同步间隔",
	}
	if len(fields) != len(wantLabels) {
		t.Fatalf("fields = %+v", fields)
	}
	for i, want := range wantLabels {
		if fields[i].label != want {
			t.Fatalf("field %d = %q, want %q", i, fields[i].label, want)
		}
	}
	if !fields[2].secret || fields[2].display != "未设置" {
		t.Fatalf("token field = %+v", fields[2])
	}
	next, err := settings.Update(cfg, "benchmark", func(c *settings.Config) error {
		c.Benchmark.BaseURL = "https://benchmark.example"
		c.Benchmark.DefaultCompletionRule = "all"
		c.Benchmark.DefaultHintLimit = 2
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	a := app{cfg: next}
	fields = benchmarkPreferences(next)
	if err = fields[2].submit(&a, "benchmark-secret"); err != nil {
		t.Fatal(err)
	}
	if token, err := settings.ReadBenchmarkToken(next.Root, next.Benchmark.BaseURL); err != nil || token != "benchmark-secret" {
		t.Fatalf("saved token = %q, %v", token, err)
	}
	fields = benchmarkPreferences(next)
	if fields[2].display != "已安全保存" || !strings.Contains(a.note, "config/private") {
		t.Fatalf("token display = %+v, note = %q", fields[2], a.note)
	}
}

func TestSettingsNavigationIncludesAutomaticEvaluation(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := app{cfg: cfg, prefs: preferences{page: 0}}
	a.configKey(tcell.NewEventKey(tcell.KeyLeft, 0, 0))
	if a.prefs.page != benchmarkPage {
		t.Fatalf("left from runtime selected page %d", a.prefs.page)
	}
	fields := a.prefs.fields(a.cfg)
	if len(fields) == 0 || fields[0].label != "Provider" {
		t.Fatalf("automatic evaluation page fields = %+v", fields)
	}
}
