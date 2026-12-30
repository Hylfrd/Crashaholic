package runtime

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/environment"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestBundledRegisteredToolsAreAvailable(t *testing.T) {
	root := os.Getenv("CTFAGENT_BUNDLED_ENV_ROOT")
	if root == "" {
		t.Skip("set CTFAGENT_BUNDLED_ENV_ROOT to the deployed data root")
	}
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tools.Runtime == nil {
		t.Fatal("bundled runtime is not configured")
	}
	for _, registered := range cfg.Tools.List {
		if registered.Guide != "" {
			if _, err := cfg.ReadGuide(registered.Guide); err != nil {
				t.Fatalf("%s guide: %v", registered.Name, err)
			}
		}
	}
	p, err := project.Create(t.TempDir(), "fixture", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	work := filepath.Join(p.Dir, "conversation", "c", "work", "s")
	source := filepath.Join(p.Dir, "conversation", "c", "source", "v001")
	shared := filepath.Join(p.Dir, "conversation", "c", "work", "shared")
	for _, dir := range []string{work, source, shared} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	var script strings.Builder
	script.WriteString("set -eu\n")
	for _, registered := range cfg.Tools.List {
		switch registered.Kind {
		case "CLI":
			for _, entry := range append([]string{registered.Path}, registered.Members...) {
				if filepath.IsAbs(entry) {
					fmt.Fprintf(&script, "test -x %q\n", entry)
				} else {
					fmt.Fprintf(&script, "command -v %q >/dev/null\n", entry)
				}
			}
		case "Python":
			fmt.Fprintf(&script, "%q -c %q\n", cfg.Tools.Interpreter(registered), "import "+registered.Path)
		}
	}
	script.WriteString("printf registered-tools-ok\n")
	cmd, err := cfg.Tools.Runtime.Command(t.Context(), environment.Scope{
		ProjectDir: p.Dir, WorkDir: work, SourceDir: source, SharedDir: shared,
		SessionID: "registered-tools-test",
	}, "/bin/bash", "--noprofile", "--norc", "-c", script.String())
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v: %s", err, output.String())
	}
}

func TestLocalMCPUsesBundledSandbox(t *testing.T) {
	root := os.Getenv("CTFAGENT_BUNDLED_ENV_ROOT")
	if root == "" {
		t.Skip("set CTFAGENT_BUNDLED_ENV_ROOT to the deployed data root")
	}
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, exposed string
	}{
		{"rea", "mcp__rea__binary_session"},
		{"playwright-mcp", "mcp__playwright-mcp__browser_navigate"},
		{"computer", "mcp__computer__screenshot"},
	} {
		t.Run(test.name, func(t *testing.T) {
			runBundledMCP(t, cfg, test.name, test.exposed)
		})
	}
}

func runBundledMCP(t *testing.T, cfg settings.Config, name, exposed string) {
	t.Helper()
	var selected *settings.Tool
	for i := range cfg.Tools.List {
		if cfg.Tools.List[i].Kind == "MCP" && cfg.Tools.List[i].Name == name {
			copy := cfg.Tools.List[i]
			copy.Exposure = "direct"
			selected = &copy
			break
		}
	}
	if selected == nil {
		t.Fatalf("bundled %s MCP is not registered", name)
	}
	cfg.Tools.List = []settings.Tool{*selected}

	p, err := project.Create(t.TempDir(), "fixture", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	projectDir := p.Dir
	workDir := filepath.Join(projectDir, "conversation", "c", "work", "s")
	sourceDir := filepath.Join(projectDir, "conversation", "c", "source", "v001")
	sharedDir := filepath.Join(projectDir, "conversation", "c", "work", "shared")
	for _, dir := range []string{workDir, sourceDir, sharedDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	r := Runtime{Config: cfg, P: p}
	r.ctx = t.Context()
	var turn agent.LocalTurn
	closeTools := r.attachExtensions(t.Context(), project.Session{
		ID: "solver-test", Role: "solver", WorkDir: workDir, SourceDir: sourceDir, SharedDir: sharedDir,
	}, &turn, "")
	defer closeTools()
	for _, available := range turn.Tools {
		if available.Name() == exposed {
			return
		}
	}
	var detail string
	_ = p.DB.QueryRow(`SELECT detail FROM events WHERE kind='tool_unavailable' ORDER BY id DESC LIMIT 1`).Scan(&detail)
	t.Fatalf("sandboxed %s MCP did not expose %s: %s", name, exposed, detail)
}
