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
	executable(t, filepath.Join(envDir, "app", "python", "bin", "python3"))
	if err := os.MkdirAll(filepath.Join(envDir, "app", "tool-runtime", "root", "usr", "share", "wine"), 0700); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(root, "bwrap")
	executable(t, launcher)
	writeManifest(t, envDir, `
version = 3
platform = "ubuntu-24.04-amd64"
app = "app"
launcher = "`+launcher+`"
sandbox = true
shell = "/bin/bash"
python = "/opt/ctfagent/python/bin/python3"
path = ["/opt/ctfagent/python/bin", "/usr/bin", "/bin"]

[[overlay]]
source = "tool-runtime/root/usr/share/wine"
target = "/usr/share/wine"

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
	scope := Scope{ProjectDir: project, WorkDir: work, SessionID: "session-a"}
	cmd, err := r.Command(context.Background(), scope, "/opt/ctfagent/python/bin/python3", "-c", "true")
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := r.ScratchPath(scope)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(cmd.Args, " ")
	for _, want := range []string{
		"--ro-bind /usr /platform/usr",
		"--ro-bind " + r.PlatformView + " /usr",
		"--ro-bind " + r.AppRoot + " /opt/ctfagent",
		"--dev /dev",
		"--bind " + filepath.Join(scratch, "home") + " /home/ctfagent",
		"--bind " + filepath.Join(scratch, "tmp") + " /tmp",
		"--bind " + filepath.Join(scratch, "run") + " /run",
		"--bind " + filepath.Join(scratch, "shm") + " /dev/shm",
		"--bind " + project + " " + project,
		"--chdir " + work,
		"-- /opt/ctfagent/python/bin/python3 -c true",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "--dev-bind") {
		t.Fatalf("host /dev was device-bound: %s", joined)
	}
	if info, err := os.Stat(filepath.Join(r.PlatformView, "share", "wine")); err != nil || !info.IsDir() {
		t.Fatalf("platform view overlay mount point: %v", err)
	}
	for _, suffix := range []string{"home", "tmp", "run", "run/ctfagent", "shm"} {
		info, err := os.Stat(filepath.Join(scratch, suffix))
		if err != nil || !info.IsDir() {
			t.Fatalf("scratch %s: %v", suffix, err)
		}
	}
	snapshot, err := os.ReadFile(filepath.Join(root, "runtime", platformFileName))
	if err != nil || !strings.Contains(string(snapshot), "profile = 'ubuntu-24.04-amd64'") {
		t.Fatalf("platform snapshot %q: %v", snapshot, err)
	}
}

func TestEnvironmentDoesNotInheritHostValues(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux runtime test")
	}
	root := t.TempDir()
	envDir := filepath.Join(root, "environment", "linux-amd64")
	writeManifest(t, envDir, `
version = 3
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

func TestCommandInjectsCommandScopedProxy(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	work := filepath.Join(project, "work", "session")
	r := &Runtime{
		Vars: map[string]string{
			"NO_PROXY": "internal.invalid",
			"no_proxy": "internal.invalid",
		},
		Path:  []string{"/bin", "/usr/bin"},
		Shell: "/bin/sh",
	}
	scope := Scope{
		ProjectDir: project,
		WorkDir:    work,
		SessionID:  "proxy-session",
		Proxy:      "http://127.0.0.1:10808",
	}
	cmd, err := r.Command(t.Context(), scope, "/bin/sh", "-c", "true")
	if err != nil {
		t.Fatal(err)
	}
	values := make(map[string]string, len(cmd.Env))
	for _, entry := range cmd.Env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	for _, key := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		if values[key] != "http://127.0.0.1:10808" {
			t.Fatalf("%s=%q env=%v", key, values[key], cmd.Env)
		}
	}
	if values["NO_PROXY"] != "internal.invalid" || values["no_proxy"] != "internal.invalid" {
		t.Fatalf("configured NO_PROXY was overwritten: %v", cmd.Env)
	}

	r.Vars = nil
	scope.Proxy = "socks5://127.0.0.1:1080"
	cmd, err = r.Command(t.Context(), scope, "/bin/sh", "-c", "true")
	if err != nil {
		t.Fatal(err)
	}
	values = make(map[string]string, len(cmd.Env))
	for _, entry := range cmd.Env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	if values["ALL_PROXY"] != "socks5h://127.0.0.1:1080" || !strings.Contains(values["NO_PROXY"], "10.0.0.0/8") {
		t.Fatalf("socks proxy env=%v", cmd.Env)
	}
	scope.Proxy = "socks4://127.0.0.1:1080"
	if _, err := r.Command(t.Context(), scope, "/bin/sh", "-c", "true"); err == nil {
		t.Fatal("unsupported proxy scheme was accepted")
	}
}

func TestLoadRejectsLegacyAndEscapingManifests(t *testing.T) {
	if _, err := Load(t.TempDir(), ""); err == nil {
		t.Fatal("empty runtime accepted")
	}
	root := t.TempDir()
	envDir := filepath.Join(root, "environment", "linux-amd64")
	writeManifest(t, envDir, `
version = 1
rootfs = "rootfs"
launcher = "/bin/true"
sandbox = true
shell = "/bin/bash"
python = "/bin/python3"
path = ["/bin"]
`)
	if _, err := Load(root, "environment/linux-amd64"); err == nil {
		t.Fatal("legacy rootfs manifest accepted")
	}
	writeManifest(t, envDir, `
version = 3
platform = "ubuntu-24.04-amd64"
app = "../escape"
launcher = "/bin/true"
sandbox = true
shell = "/bin/bash"
python = "/bin/python3"
path = ["/bin", "/usr/bin"]
`)
	if _, err := Load(root, "environment/linux-amd64"); err == nil {
		t.Fatal("escaping app root accepted")
	}
	if err := os.MkdirAll(filepath.Join(envDir, "app", "bad-overlay"), 0700); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, envDir, `
version = 3
platform = "ubuntu-24.04-amd64"
app = "app"
launcher = "/bin/true"
sandbox = true
shell = "/bin/bash"
python = "/bin/sh"
path = ["/bin", "/usr/bin"]

[[overlay]]
source = "bad-overlay"
target = "/usr"
`)
	if _, err := Load(root, "environment/linux-amd64"); err == nil {
		t.Fatal("unsafe broad overlay accepted")
	}
}

func TestBundledRuntimeIntegration(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux sandbox integration")
	}
	configured := os.Getenv("CTFAGENT_BUNDLED_ENV_DIR")
	if configured == "" {
		root := os.Getenv("CTFAGENT_BUNDLED_ENV_ROOT")
		if root == "" {
			t.Skip("set CTFAGENT_BUNDLED_ENV_ROOT to the deployed data root")
		}
		configured = filepath.Join(root, "environment", "linux-amd64")
	}
	if _, err := os.Stat(configured); err != nil {
		t.Skip("set CTFAGENT_BUNDLED_ENV_ROOT to the deployed data root")
	}
	r, err := Load(t.TempDir(), configured)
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
	scope := Scope{
		ProjectDir: project, WorkDir: work, SourceDir: source, SharedDir: shared,
		SessionID: "integration-session",
	}
	script := `
set -eu
test -z "${CTFAGENT_HOST_SECRET+x}"
test ! -e /home/hylfrd/ctfagent/config/private
test ! -e /mnt/d
printf project > "$CTF_WORK_DIR/persisted-project-file"
printf home > "$HOME/home-marker"
mkdir -p "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_STATE_HOME"
printf config > "$XDG_CONFIG_HOME/config-marker"
printf cache > "$XDG_CACHE_HOME/cache-marker"
printf data > "$XDG_DATA_HOME/data-marker"
printf state > "$XDG_STATE_HOME/state-marker"
printf runtime > "$XDG_RUNTIME_DIR/runtime-marker"
printf tmp > "$TMPDIR/tmp-marker"
printf shm > /dev/shm/shm-marker
for target in /usr/.ctfagent-write-test /opt/ctfagent/.ctfagent-write-test /etc/.ctfagent-write-test; do
    if (printf bad > "$target") 2>/dev/null; then
        echo "unexpected write: $target"
        exit 1
    fi
done
python -c 'import z3,capstone,Crypto,sympy,fpylll'
`
	run := func(scope Scope, script string) string {
		t.Helper()
		cmd, err := r.Command(context.Background(), scope, "/bin/bash", "--noprofile", "--norc", "-c", script)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v: %s", err, output.String())
		}
		return output.String()
	}
	run(scope, script)
	run(scope, `set -eu
test "$(cat "$HOME/home-marker")" = home
test "$(cat "$TMPDIR/tmp-marker")" = tmp
test "$(cat /dev/shm/shm-marker)" = shm
test "$(cat "$XDG_RUNTIME_DIR/runtime-marker")" = runtime
`)
	other := scope
	other.SessionID = "integration-session-other"
	run(other, `set -eu
test ! -e "$HOME/home-marker"
test ! -e /dev/shm/shm-marker
printf isolated > "$HOME/other-marker"
`)
	scratch, err := r.ScratchPath(scope)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(work, "persisted-project-file"):                     "project",
		filepath.Join(scratch, "home", "home-marker"):                     "home",
		filepath.Join(scratch, "home", ".cache", "cache-marker"):          "cache",
		filepath.Join(scratch, "home", ".config", "config-marker"):        "config",
		filepath.Join(scratch, "home", ".local", "share", "data-marker"):  "data",
		filepath.Join(scratch, "home", ".local", "state", "state-marker"): "state",
		filepath.Join(scratch, "tmp", "tmp-marker"):                       "tmp",
		filepath.Join(scratch, "run", "ctfagent", "runtime-marker"):       "runtime",
		filepath.Join(scratch, "shm", "shm-marker"):                       "shm",
	} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("backing %s = %q, %v", path, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(work, ".home")); !os.IsNotExist(err) {
		t.Fatalf("project contains legacy .home: %v", err)
	}
	if err := r.RemoveSessionScratch(project, scope.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Fatalf("session scratch survived cleanup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "persisted-project-file")); err != nil {
		t.Fatalf("cleanup removed project data: %v", err)
	}
}

func TestBundledBrowserWritesProfileAndScreenshot(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux sandbox integration")
	}
	configured := os.Getenv("CTFAGENT_BUNDLED_ENV_DIR")
	if configured == "" {
		root := os.Getenv("CTFAGENT_BUNDLED_ENV_ROOT")
		if root == "" {
			t.Skip("set CTFAGENT_BUNDLED_ENV_ROOT to the deployed data root")
		}
		configured = filepath.Join(root, "environment", "linux-amd64")
	}
	r, err := Load(t.TempDir(), configured)
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(t.TempDir(), "browser-project")
	work := filepath.Join(project, "work")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(work, "browser-write.mjs")
	const source = `
import { chromium } from '/opt/ctfagent/extensions/browser/node_modules/playwright/index.mjs';
const profile = process.env.XDG_CACHE_HOME + '/ctfagent-browser-profile';
async function capture(output) {
  const context = await chromium.launchPersistentContext(profile, {
    headless: true,
    executablePath: '/opt/ctfagent/extensions/browser/bin/chrome-headless-shell',
    args: ['--no-sandbox'],
  });
  try {
    const page = context.pages()[0] ?? await context.newPage();
    await page.setContent('<meta charset="utf-8"><h1>browser-write-测试</h1>');
    await page.screenshot({ path: output });
    console.log(await page.title());
  } finally {
    await context.close();
  }
}
await capture(process.argv[2]);
await capture(process.argv[3]);
`
	if err := os.WriteFile(script, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	scope := Scope{ProjectDir: project, WorkDir: work, SessionID: "browser-session"}
	cmd, err := r.Command(
		context.Background(), scope,
		"/opt/ctfagent/runtimes/node/bin/node", script,
		filepath.Join(work, "browser-write-1.png"), filepath.Join(work, "browser-write-2.png"),
	)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		t.Fatalf("Chromium write test: %v: %s", err, output.String())
	}
	for _, name := range []string{"browser-write-1.png", "browser-write-2.png"} {
		data, err := os.ReadFile(filepath.Join(work, name))
		if err != nil || len(data) < 8 || string(data[:8]) != "\x89PNG\r\n\x1a\n" {
			t.Fatalf("%s is not a PNG: len=%d err=%v", name, len(data), err)
		}
	}
	scratch, err := r.ScratchPath(scope)
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(scratch, "home", ".cache", "ctfagent-browser-profile")
	profileFiles := 0
	if err := filepath.WalkDir(profile, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			profileFiles++
		}
		return nil
	}); err != nil {
		t.Fatalf("walk Chromium profile: %v", err)
	}
	if profileFiles == 0 {
		t.Fatal("Chromium profile persisted no files in scratch")
	}
	if _, err := os.Stat(filepath.Join(work, ".cache")); !os.IsNotExist(err) {
		t.Fatalf("browser wrote into the project cache: %v", err)
	}
	if err := r.RemoveSessionScratch(project, scope.SessionID); err != nil {
		t.Fatal(err)
	}
}

func TestBundledProxyIntegration(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux sandbox integration")
	}
	root := os.Getenv("CTFAGENT_BUNDLED_ENV_ROOT")
	proxy := strings.TrimSpace(os.Getenv("CTFAGENT_TEST_PROXY"))
	target := strings.TrimSpace(os.Getenv("CTFAGENT_TEST_URL"))
	if root == "" || proxy == "" || target == "" {
		t.Skip("set CTFAGENT_BUNDLED_ENV_ROOT, CTFAGENT_TEST_PROXY and CTFAGENT_TEST_URL")
	}
	r, err := Load(root, "environment/linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(t.TempDir(), "proxy-project")
	work := filepath.Join(project, "work")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	scope := Scope{
		ProjectDir: project,
		WorkDir:    work,
		SessionID:  "proxy-integration",
		Proxy:      proxy,
	}
	script := `
set -eu
test "$HTTPS_PROXY" = "$2"
test "$https_proxy" = "$2"
test "$ALL_PROXY" = "$2"
case ",$NO_PROXY," in
  *,127.0.0.0/8,*|*,127.0.0.1,*) ;;
  *) echo "missing loopback NO_PROXY" >&2; exit 1 ;;
esac
python3 -c 'import sys,urllib.request; urllib.request.urlopen(sys.argv[1], timeout=25).read(64)' "$1"
curl -fsSL --max-time 25 "$1" | head -c 64 >/dev/null
getent ahostsv4 "$(python3 -c 'import sys,urllib.parse; print(urllib.parse.urlsplit(sys.argv[1]).hostname)' "$1")" >/dev/null
python3 -c 'import sys,urllib.request; urllib.request.build_opener(urllib.request.ProxyHandler({})).open(sys.argv[1], timeout=25).read(64)' "$1"
printf proxy-integration-ok
`
	cmd, err := r.Command(t.Context(), scope, "/bin/bash", "--noprofile", "--norc", "-c", script, "proxy-check", target, proxy)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		t.Fatalf("bundled proxy integration: %v: %s", err, output.String())
	}
	if !strings.Contains(output.String(), "proxy-integration-ok") {
		t.Fatalf("proxy integration output=%q", output.String())
	}
}
