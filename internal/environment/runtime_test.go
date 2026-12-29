package environment

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func executable(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
}

func writeManifest(t *testing.T, envDir, body string) {
	t.Helper()
	if err := os.MkdirAll(envDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, manifestName), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSandboxAndBuildArguments(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux sandbox test")
	}
	root := t.TempDir()
	envDir := filepath.Join(root, "environment", "linux-amd64")
	executable(t, filepath.Join(envDir, "rootfs", "bin", "bash"))
	executable(t, filepath.Join(envDir, "rootfs", "opt", "python", "bin", "python3"))
	launcher := filepath.Join(root, "bwrap")
	executable(t, launcher)
	writeManifest(t, envDir, `
version = 1
rootfs = "rootfs"
launcher = "`+launcher+`"
sandbox = true
shell = "/bin/bash"
python = "/opt/python/bin/python3"
path = ["/opt/python/bin", "/usr/bin", "/bin"]

[vars]
LANG = "C.UTF-8"
PYTHONNOUSERSITE = "1"
`)
	r, err := Load(root, "environment/linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(root, "project", "p")
	work := filepath.Join(project, "conversation", "c", "work", "s")
	cmd, err := r.Command(context.Background(), Scope{ProjectDir: project, WorkDir: work}, "/bin/bash", "-c", "true")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(cmd.Args, " ")
	for _, want := range []string{"--ro-bind " + r.RootFS + " /", "--bind " + project + " " + project, "--chdir " + work, "-- /bin/bash -c true"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args missing %q: %s", want, joined)
		}
	}
}

func TestEnvironmentDoesNotInheritHostValues(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux runtime test")
	}
	root := t.TempDir()
	envDir := filepath.Join(root, "environment", "linux-amd64")
	writeManifest(t, envDir, `
version = 1
sandbox = false
shell = "/bin/sh"
python = "/bin/sh"
path = ["/bin", "/usr/bin"]

[vars]
LANG = "C.UTF-8"
`)
	r, err := Load(root, "environment/linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CTFAGENT_HOST_SECRET", "do-not-leak")
	env := strings.Join(r.Env(filepath.Join(root, "work"), "", ""), "\n")
	if strings.Contains(env, "CTFAGENT_HOST_SECRET") || strings.Contains(env, "do-not-leak") {
		t.Fatal(env)
	}
	if !strings.Contains(env, "PATH=/bin:/usr/bin") || !strings.Contains(env, "HOME="+filepath.Join(root, "work", ".home")) {
		t.Fatal(env)
	}
}

func TestLoadRejectsUnconfiguredOrEscapingPaths(t *testing.T) {
	if _, err := Load(t.TempDir(), ""); err == nil {
		t.Fatal("empty runtime accepted")
	}
	root := t.TempDir()
	writeManifest(t, filepath.Join(root, "environment", "linux-amd64"), `
version = 1
rootfs = "../escape"
launcher = "/bin/true"
sandbox = true
shell = "/bin/bash"
python = "/bin/python3"
path = ["/bin"]
`)
	if _, err := Load(root, "environment/linux-amd64"); err == nil {
		t.Fatal("escaping rootfs accepted")
	}
}

func TestBundledRuntimeIntegration(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux sandbox integration")
	}
	root := os.Getenv("CTFAGENT_BUNDLED_ENV_ROOT")
	if root == "" {
		t.Skip("set CTFAGENT_BUNDLED_ENV_ROOT to the deployed data root")
	}
	r, err := Load(root, "environment/linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(t.TempDir(), "project")
	work := filepath.Join(project, "conversation", "c", "work", "s")
	source := filepath.Join(project, "conversation", "c", "source", "v001")
	shared := filepath.Join(project, "conversation", "c", "work", "shared")
	for _, dir := range []string{work, source, shared} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CTFAGENT_HOST_SECRET", "must-not-cross")
	cmd, err := r.Command(context.Background(), Scope{
		ProjectDir: project, WorkDir: work, SourceDir: source, SharedDir: shared,
	}, "/bin/bash", "--noprofile", "--norc", "-c", `
set -eu
test -z "${CTFAGENT_HOST_SECRET+x}"
test ! -e /home/hylfrd/ctfagent/config/private
test ! -w /usr
python -c 'import z3,capstone,Crypto,sympy,fpylll'
printf bundled > result
`)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v: %s", err, output.String())
	}
	data, err := os.ReadFile(filepath.Join(work, "result"))
	if err != nil || string(data) != "bundled" {
		t.Fatalf("project result %q err=%v", data, err)
	}
}
