package runtime

import (
	"runtime"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/environment"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestExtensionsUseFixedRuntimeEnvironment(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux runtime environment test")
	}
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tools.Runtime = &environment.Runtime{
		Dir: "/opt/ctfagent/environment/linux-amd64", Sandbox: true,
		Shell: "/bin/bash", Python: "/opt/ctfagent/python/bin/python3",
		Path: []string{"/opt/ctfagent/python/bin", "/usr/bin", "/bin"},
	}
	cfg.Tools.List = []settings.Tool{
		{Kind: "Python", Name: "CSV", Path: "csv", Summary: "CSV analysis"},
		{Kind: "CLI", Name: "Media", Path: "ffmpeg", Members: []string{"ffprobe"}, Summary: "media"},
	}
	r := Runtime{Config: cfg}
	var turn agent.LocalTurn
	closeTools := r.attachExtensions(t.Context(), project.Session{Role: "solver"}, &turn, "")
	closeTools()
	for _, want := range []string{
		"运行环境：/opt/ctfagent/environment/linux-amd64",
		"/opt/ctfagent/python/bin/python3 · import csv",
		"ffmpeg, ffprobe",
	} {
		if !strings.Contains(turn.Prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, turn.Prompt)
		}
	}
}
