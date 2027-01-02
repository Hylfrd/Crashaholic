// Package environment loads one fixed application runtime on top of the
// supported Ubuntu host platform. It never searches the host PATH: every
// executable is registered by the environment manifest and resolved either in
// the application bundle or at a fixed platform path.
package environment

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const (
	manifestName = "runtime.toml"
	maxManifest  = 1 << 20
	manifestVer  = 3
	appMount     = "/opt/ctfagent"
)

type overlayManifest struct {
	Source string `toml:"source"`
	Target string `toml:"target"`
}

type manifest struct {
	Version  int               `toml:"version"`
	Platform string            `toml:"platform,omitempty"`
	App      string            `toml:"app,omitempty"`
	Launcher string            `toml:"launcher,omitempty"`
	Sandbox  bool              `toml:"sandbox"`
	Shell    string            `toml:"shell"`
	Python   string            `toml:"python"`
	Path     []string          `toml:"path"`
	Vars     map[string]string `toml:"vars,omitempty"`
	Overlays []overlayManifest `toml:"overlay,omitempty"`
}

// Overlay exposes one validated application directory or file at a fixed
// read-only system path inside the sandbox.
type Overlay struct {
	Source string
	Target string
}

// Runtime is the resolved environment used by shell and stdio MCP processes.
type Runtime struct {
	Dir          string
	DataRoot     string
	AppRoot      string
	ScratchRoot  string
	PlatformView string
	Platform     string
	Launcher     string
	Sandbox      bool
	Shell        string
	Python       string
	Path         []string
	Vars         map[string]string
	Overlays     []Overlay
}

// Scope identifies the project boundary and the session scratch identity.
type Scope struct {
	ProjectDir string
	WorkDir    string
	SourceDir  string
	SharedDir  string
	SessionID  string
	// Proxy is an optional command-scoped outbound proxy. It is applied only
	// to this child environment; the service and VPN processes never inherit it.
	Proxy string
}

// Load reads a manifest from dataRoot/configured and validates every
// registered executable before a project starts.
func Load(dataRoot, configured string) (*Runtime, error) {
	configured = strings.TrimSpace(configured)
	if configured == "" {
		return nil, errors.New("runtime environment is not configured")
	}
	if strings.TrimSpace(dataRoot) == "" {
		return nil, errors.New("runtime data root is not configured")
	}
	dataRoot, err := filepath.Abs(dataRoot)
	if err != nil {
		return nil, err
	}
	dir := configured
	if !filepath.IsAbs(dir) {
		if !filepath.IsLocal(dir) {
			return nil, errors.New("runtime environment path escapes the data root")
		}
		dir = filepath.Join(dataRoot, dir)
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("runtime environment directory is invalid")
	}
	path := filepath.Join(dir, manifestName)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxManifest {
		return nil, errors.New("runtime environment manifest is invalid")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw manifest
	if err := toml.NewDecoder(strings.NewReader(string(data))).DisallowUnknownFields().Decode(&raw); err != nil {
		return nil, fmt.Errorf("runtime environment manifest: %w", err)
	}
	if raw.Version != manifestVer || strings.TrimSpace(raw.Shell) == "" || strings.TrimSpace(raw.Python) == "" || len(raw.Path) == 0 {
		return nil, errors.New("runtime environment manifest is incomplete or unsupported")
	}
	r := &Runtime{
		Dir: dir, DataRoot: dataRoot, Sandbox: raw.Sandbox,
		Shell: raw.Shell, Python: raw.Python,
		Path: append([]string(nil), raw.Path...), Vars: make(map[string]string, len(raw.Vars)),
	}
	for _, overlay := range raw.Overlays {
		source := strings.TrimSpace(overlay.Source)
		target := strings.TrimSpace(overlay.Target)
		if !filepath.IsLocal(source) || source == "." || filepath.Clean(source) != source ||
			!filepath.IsAbs(target) || filepath.Clean(target) != target || !allowedOverlayTarget(target) {
			return nil, fmt.Errorf("runtime overlay %q -> %q is invalid", source, target)
		}
		r.Overlays = append(r.Overlays, Overlay{Source: source, Target: target})
	}
	for key, value := range raw.Vars {
		if !validEnvKey(key) || strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("runtime environment variable %q is invalid", key)
		}
		switch key {
		case "PATH", "HOME", "TMPDIR", "SHELL",
			"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR",
			"LD_PRELOAD", "LD_LIBRARY_PATH":
			return nil, fmt.Errorf("runtime environment variable %q is managed by the runtime", key)
		}
		r.Vars[key] = value
	}
	if r.Sandbox {
		if strings.TrimSpace(raw.Platform) == "" || strings.TrimSpace(raw.App) == "" || raw.Launcher == "" {
			return nil, errors.New("sandboxed runtime requires platform, app, and launcher")
		}
		if !filepath.IsAbs(raw.Launcher) {
			return nil, errors.New("sandbox launcher must be an absolute path")
		}
		if !filepath.IsLocal(raw.App) {
			return nil, errors.New("sandbox app must stay inside the environment directory")
		}
		r.AppRoot = filepath.Join(dir, raw.App)
		r.Launcher = filepath.Clean(raw.Launcher)
		r.ScratchRoot = filepath.Join(dataRoot, "runtime", "sessions")
		if err := requireExecutable(r.Launcher); err != nil {
			return nil, fmt.Errorf("sandbox launcher: %w", err)
		}
		if info, err := os.Lstat(r.AppRoot); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("sandbox application root is invalid")
		}
		for _, overlay := range r.Overlays {
			host := filepath.Join(r.AppRoot, filepath.FromSlash(overlay.Source))
			if !within(r.AppRoot, host) {
				return nil, fmt.Errorf("runtime overlay %q escapes the application root", overlay.Source)
			}
			if _, err := os.Lstat(host); err != nil {
				return nil, fmt.Errorf("runtime overlay %q: %w", overlay.Source, err)
			}
			real, err := filepath.EvalSymlinks(host)
			if err != nil || !within(r.AppRoot, real) {
				return nil, fmt.Errorf("runtime overlay %q resolves outside the application root", overlay.Source)
			}
		}
		snapshot, err := detectPlatform(dataRoot, raw.Platform, r.AppRoot)
		if err != nil {
			return nil, err
		}
		r.Platform = snapshot.Profile
		r.PlatformView, err = buildPlatformView(dataRoot, r.AppRoot, r.Overlays)
		if err != nil {
			return nil, err
		}
		for _, entry := range []string{r.Shell, r.Python} {
			host, err := r.hostPath(entry)
			if err != nil {
				return nil, err
			}
			if err := r.requireSandboxExecutable(host); err != nil {
				return nil, fmt.Errorf("runtime executable %q: %w", entry, err)
			}
		}
		for _, entry := range r.Path {
			if !filepath.IsAbs(entry) || filepath.Clean(entry) != entry || entry == "/" {
				return nil, fmt.Errorf("runtime PATH entry %q must be an absolute directory", entry)
			}
			host, err := r.hostPath(entry)
			if err != nil {
				return nil, err
			}
			info, err := os.Stat(host)
			if err != nil || !info.IsDir() {
				return nil, fmt.Errorf("runtime PATH entry %q is not a directory", entry)
			}
		}
	} else {
		if err := requireExecutable(r.Shell); err != nil {
			return nil, fmt.Errorf("runtime shell: %w", err)
		}
		if err := requireExecutable(r.Python); err != nil {
			return nil, fmt.Errorf("runtime Python: %w", err)
		}
		for _, entry := range r.Path {
			if !filepath.IsAbs(entry) {
				return nil, fmt.Errorf("runtime PATH entry %q must be absolute", entry)
			}
		}
	}
	return r, nil
}

func validEnvKey(key string) bool {
	if key == "" || key[0] >= '0' && key[0] <= '9' {
		return false
	}
	for _, r := range key {
		if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func requireExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return errors.New("not an executable regular file")
	}
	return nil
}

// hostPath maps an application path into its read-only host backing tree.
// Platform commands stay at their canonical host paths because only /usr is
// exposed read-only to the sandbox.
func (r *Runtime) hostPath(inner string) (string, error) {
	if !filepath.IsAbs(inner) {
		return "", fmt.Errorf("sandbox path %q is not absolute", inner)
	}
	clean := filepath.Clean(inner)
	if clean == appMount || within(appMount, clean) {
		rel, err := filepath.Rel(appMount, clean)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("sandbox path %q escapes the application root", inner)
		}
		return filepath.Join(r.AppRoot, rel), nil
	}
	if allowedSystemPath(clean) {
		return clean, nil
	}
	return "", fmt.Errorf("sandbox path %q is outside the application and platform roots", inner)
}

func allowedSystemPath(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	for _, root := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64"} {
		if path == root || within(root, path) {
			return true
		}
	}
	return false
}

func allowedOverlayTarget(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	for _, exact := range []string{
		"/etc", "/usr", "/usr/bin", "/usr/sbin", "/usr/lib",
		"/usr/lib/x86_64-linux-gnu", "/usr/libexec", "/usr/share",
	} {
		if path == exact {
			return false
		}
	}
	for _, root := range []string{"/etc", "/usr/bin", "/usr/include", "/usr/lib", "/usr/libexec", "/usr/share"} {
		if within(root, path) {
			return true
		}
	}
	return false
}

func (r *Runtime) requireSandboxExecutable(host string) error {
	if err := requireExecutable(host); err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(host)
	if err != nil {
		return err
	}
	if within(r.AppRoot, real) || allowedSystemPath(real) {
		return nil
	}
	return errors.New("executable resolves outside the application and platform roots")
}

// ValidateCommand verifies an explicit command registered by tools.toml.
// Bare names are valid and resolve only through the runtime PATH.
func (r *Runtime) ValidateCommand(command string) error {
	command = strings.TrimSpace(command)
	if command == "" || strings.ContainsAny(command, "\r\n\x00") {
		return errors.New("runtime command is empty or invalid")
	}
	if filepath.IsAbs(command) {
		if r.Sandbox {
			host, err := r.hostPath(command)
			if err != nil {
				return err
			}
			return r.requireSandboxExecutable(host)
		}
		return requireExecutable(command)
	}
	if filepath.Base(command) != command || command == "." || command == ".." {
		return fmt.Errorf("runtime command %q must be a name or an absolute path", command)
	}
	return nil
}

// Resolve returns the fixed manifest entry for the few commands whose exact
// interpreter is significant. Ordinary commands are resolved by the child
// PATH inside the fixed environment, never by the host runtime.
func (r *Runtime) Resolve(command string) string {
	switch command {
	case "shell", r.Shell:
		return r.Shell
	case "python", "python3":
		return r.Python
	default:
		return command
	}
}

// Env builds a complete allowlisted environment for non-sandboxed test hosts.
func (r *Runtime) Env(workDir, sourceDir, sharedDir string) []string {
	return sortedEnvironment(r.environmentValues(workDir, sourceDir, sharedDir))
}

func (r *Runtime) environmentValues(workDir, sourceDir, sharedDir string) map[string]string {
	home := filepath.Join(workDir, ".home")
	tmp := filepath.Join(workDir, ".tmp")
	cache := filepath.Join(workDir, ".cache")
	values := make(map[string]string, len(r.Vars)+10)
	for key, value := range r.Vars {
		values[key] = value
	}
	values["PATH"] = strings.Join(r.Path, string(os.PathListSeparator))
	values["HOME"] = home
	values["TMPDIR"] = tmp
	values["XDG_CACHE_HOME"] = cache
	values["SHELL"] = r.Shell
	values["CTF_WORK_DIR"] = workDir
	if sourceDir != "" {
		values["CTF_SOURCE_DIR"] = sourceDir
	}
	if sharedDir != "" {
		values["CTF_SHARED_DIR"] = sharedDir
	}
	return values
}

func (r *Runtime) sandboxEnv(scope Scope) ([]string, error) {
	values := make(map[string]string, len(r.Vars)+16)
	for key, value := range r.Vars {
		values[key] = value
	}
	values["PATH"] = strings.Join(r.Path, string(os.PathListSeparator))
	values["HOME"] = "/home/ctfagent"
	values["TMPDIR"] = "/tmp"
	values["XDG_CACHE_HOME"] = "/home/ctfagent/.cache"
	values["XDG_CONFIG_HOME"] = "/home/ctfagent/.config"
	values["XDG_DATA_HOME"] = "/home/ctfagent/.local/share"
	values["XDG_STATE_HOME"] = "/home/ctfagent/.local/state"
	values["XDG_RUNTIME_DIR"] = "/run/ctfagent"
	values["SHELL"] = r.Shell
	values["CTF_WORK_DIR"] = scope.WorkDir
	if scope.SourceDir != "" {
		values["CTF_SOURCE_DIR"] = scope.SourceDir
	}
	if scope.SharedDir != "" {
		values["CTF_SHARED_DIR"] = scope.SharedDir
	}
	if err := applyScopeProxy(values, scope.Proxy); err != nil {
		return nil, err
	}
	return sortedEnvironment(values), nil
}

const defaultNoProxy = "localhost,127.0.0.0/8,::1,10.0.0.0/8,100.64.0.0/10,169.254.0.0/16,172.16.0.0/12,192.168.0.0/16,198.18.0.0/15,fc00::/7,fe80::/10"

// applyScopeProxy adds conventional proxy variables without inheriting any
// host environment. NO_PROXY keeps loopback and private/VPN networks on their
// direct routes so a public egress proxy cannot capture private targets.
func applyScopeProxy(values map[string]string, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.Path != "" && u.Path != "/" {
		return errors.New("proxy address must be an HTTP(S) or SOCKS5 URL without credentials")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h" {
		return errors.New("proxy address must use http, https, socks5 or socks5h")
	}
	value := u.String()
	all := value
	if scheme == "socks5" {
		remoteDNS := *u
		remoteDNS.Scheme = "socks5h"
		all = remoteDNS.String()
	}
	values["HTTP_PROXY"], values["http_proxy"] = value, value
	values["HTTPS_PROXY"], values["https_proxy"] = value, value
	values["ALL_PROXY"], values["all_proxy"] = all, all
	noProxy := strings.TrimSpace(values["NO_PROXY"])
	if noProxy == "" {
		noProxy = strings.TrimSpace(values["no_proxy"])
	}
	if noProxy == "" {
		noProxy = defaultNoProxy
	}
	values["NO_PROXY"], values["no_proxy"] = noProxy, noProxy
	return nil
}

func sortedEnvironment(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+values[key])
	}
	return out
}

func scratchKey(value string) string {
	sum := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%x", sum[:])
}

// ScratchPath returns the host backing directory for one project session.
// It is stable across Bash, background jobs, and MCP processes in that session.
func (r *Runtime) ScratchPath(scope Scope) (string, error) {
	if !r.Sandbox || r.ScratchRoot == "" {
		return "", errors.New("scratch is available only for a sandboxed runtime")
	}
	project, err := filepath.Abs(scope.ProjectDir)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(scope.SessionID) == "" || strings.ContainsRune(scope.SessionID, 0) {
		return "", errors.New("sandbox session id is required")
	}
	path := filepath.Join(r.ScratchRoot, scratchKey(project), scratchKey(scope.SessionID))
	if !within(r.ScratchRoot, path) {
		return "", errors.New("scratch path escapes runtime state")
	}
	return path, nil
}

func (r *Runtime) prepareScratch(scope Scope) (string, error) {
	path, err := r.ScratchPath(scope)
	if err != nil {
		return "", err
	}
	for _, dir := range []string{
		r.ScratchRoot,
		filepath.Dir(path),
		path,
		filepath.Join(path, "home"),
		filepath.Join(path, "home", ".cache"),
		filepath.Join(path, "home", ".config"),
		filepath.Join(path, "home", ".local", "share"),
		filepath.Join(path, "home", ".local", "state"),
		filepath.Join(path, "tmp"),
		filepath.Join(path, "run"),
		filepath.Join(path, "run", "ctfagent"),
		filepath.Join(path, "shm"),
	} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("session scratch directory %s is invalid", dir)
		}
	}
	for _, dir := range []string{".X11-unix", ".ICE-unix"} {
		x11 := filepath.Join(path, "tmp", dir)
		if err := os.MkdirAll(x11, 0700); err != nil {
			return "", err
		}
		if err := os.Chmod(x11, 0o1777); err != nil {
			return "", err
		}
	}
	return path, nil
}

// RemoveSessionScratch deletes only the derived scratch directory for one
// session. The project directory is never part of this operation.
func (r *Runtime) RemoveSessionScratch(projectDir, sessionID string) error {
	if !r.Sandbox || r.ScratchRoot == "" || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	project, err := filepath.Abs(projectDir)
	if err != nil {
		return err
	}
	path := filepath.Join(r.ScratchRoot, scratchKey(project), scratchKey(sessionID))
	if !within(r.ScratchRoot, path) {
		return errors.New("scratch cleanup path escapes runtime state")
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(path))
	return nil
}

// RemoveProjectScratch deletes all session scratch directories for one
// project. Session-specific cleanup is preferred while the service is running.
func (r *Runtime) RemoveProjectScratch(projectDir string) error {
	if !r.Sandbox || r.ScratchRoot == "" {
		return nil
	}
	project, err := filepath.Abs(projectDir)
	if err != nil {
		return err
	}
	path := filepath.Join(r.ScratchRoot, scratchKey(project))
	if !within(r.ScratchRoot, path) {
		return errors.New("scratch cleanup path escapes runtime state")
	}
	return os.RemoveAll(path)
}

// Command starts executable inside the fixed platform and application view.
// The current project is the only persistent writable host directory. Session
// scratch is writable for HOME, tmp, run, and shared memory only.
func (r *Runtime) Command(ctx context.Context, scope Scope, executable string, args ...string) (*exec.Cmd, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.ProjectDir == "" || scope.WorkDir == "" {
		return nil, errors.New("sandbox requires project and working directories")
	}
	projectDir, err := filepath.Abs(scope.ProjectDir)
	if err != nil {
		return nil, err
	}
	workDir, err := filepath.Abs(scope.WorkDir)
	if err != nil {
		return nil, err
	}
	if !within(projectDir, workDir) {
		return nil, errors.New("working directory escapes the project")
	}
	if scope.SourceDir != "" && !within(projectDir, scope.SourceDir) ||
		scope.SharedDir != "" && !within(projectDir, scope.SharedDir) {
		return nil, errors.New("runtime directory escapes the project")
	}
	if executable == "" || strings.ContainsRune(executable, 0) || slicesContainsNUL(args) {
		return nil, errors.New("runtime command is invalid")
	}
	for _, value := range []string{scope.WorkDir, scope.SourceDir, scope.SharedDir} {
		if value == "" {
			continue
		}
		if err := os.MkdirAll(value, 0700); err != nil {
			return nil, err
		}
	}
	if !r.Sandbox {
		for _, dir := range []string{
			filepath.Join(workDir, ".home"),
			filepath.Join(workDir, ".tmp"),
			filepath.Join(workDir, ".cache"),
		} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return nil, err
			}
		}
		cmd := exec.CommandContext(ctx, executable, args...)
		cmd.Dir = workDir
		values := r.environmentValues(workDir, scope.SourceDir, scope.SharedDir)
		if err := applyScopeProxy(values, scope.Proxy); err != nil {
			return nil, err
		}
		cmd.Env = sortedEnvironment(values)
		return cmd, nil
	}
	if !r.validSandboxExecutable(executable) {
		return nil, errors.New("runtime executable is outside the application and platform roots")
	}
	scope.ProjectDir = projectDir
	scope.WorkDir = workDir
	scratch, err := r.prepareScratch(scope)
	if err != nil {
		return nil, err
	}
	proxyDNS := ""
	if strings.TrimSpace(scope.Proxy) != "" {
		// Public TCP is redirected through redsocks by the WSL deployment.
		// Force DNS over TCP only inside proxy-enabled sandboxes so tools that
		// ignore proxy variables still resolve names. Automatic VPN scopes do
		// not receive this file and keep their direct/VPN resolver.
		proxyDNS = filepath.Join(scratch, "run", "resolv.conf")
		if err := os.WriteFile(proxyDNS, []byte("nameserver 1.1.1.1\nnameserver 8.8.8.8\noptions use-vc timeout:2 attempts:2\n"), 0600); err != nil {
			return nil, err
		}
	}
	bwrap := []string{
		"--die-with-parent", "--new-session",
		"--unshare-user", "--unshare-pid", "--unshare-uts", "--unshare-ipc",
	}
	if r.PlatformView == "" {
		bwrap = append(bwrap, "--ro-bind", "/usr", "/usr")
	} else {
		bwrap = append(bwrap,
			"--ro-bind", "/usr", "/platform/usr",
			"--ro-bind", r.PlatformView, "/usr",
		)
	}
	bwrap = append(bwrap,
		"--symlink", "usr/bin", "/bin",
		"--symlink", "usr/sbin", "/sbin",
		"--symlink", "usr/lib", "/lib",
		"--symlink", "usr/lib64", "/lib64",
		"--ro-bind", r.AppRoot, appMount,
		"--proc", "/proc",
		"--dev", "/dev",
		"--ro-bind", "/sys", "/sys",
	)
	for _, overlay := range r.Overlays {
		if strings.HasPrefix(overlay.Target, "/usr/") {
			// The generated platform view contains hard-linked application
			// overlay trees at these canonical paths.
			continue
		}
		bwrap = append(bwrap,
			"--ro-bind", filepath.Join(r.AppRoot, filepath.FromSlash(overlay.Source)), overlay.Target,
		)
	}
	for _, source := range []string{"/etc/alternatives", "/etc/ssl", "/etc/ca-certificates"} {
		bwrap = append(bwrap, "--ro-bind-try", source, source)
	}
	for _, path := range []string{
		"/etc/hosts", "/etc/resolv.conf", "/etc/hostname",
		"/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d",
		"/etc/nsswitch.conf", "/etc/passwd", "/etc/group",
		"/etc/localtime", "/etc/os-release", "/etc/fonts", "/etc/mime.types",
		"/etc/java-21-openjdk", "/etc/dotnet", "/etc/wine",
	} {
		if path == "/etc/resolv.conf" && proxyDNS != "" {
			continue
		}
		bwrap = append(bwrap, "--ro-bind-try", path, path)
	}
	if proxyDNS != "" {
		bwrap = append(bwrap, "--ro-bind", proxyDNS, "/etc/resolv.conf")
	}
	bwrap = append(bwrap,
		"--bind", filepath.Join(scratch, "home"), "/home/ctfagent",
		"--bind", filepath.Join(scratch, "tmp"), "/tmp",
		"--bind", filepath.Join(scratch, "tmp"), "/var/tmp",
		"--bind", filepath.Join(scratch, "run"), "/run",
		"--bind", filepath.Join(scratch, "shm"), "/dev/shm",
		"--bind", projectDir, projectDir,
		// The synthetic root only exists to hold the explicit mounts above.
		// Freeze it after setup so /etc, /var, and any accidental new top-level
		// paths cannot become task storage.
		"--remount-ro", "/",
		"--chdir", workDir,
		"--",
		executable,
	)
	bwrap = append(bwrap, args...)
	cmd := exec.CommandContext(ctx, r.Launcher, bwrap...)
	// Bubblewrap receives only the runtime's allowlisted environment, never the
	// supervisor's model keys, contest credentials, or global desktop-library
	// overrides.
	cmd.Env, err = r.sandboxEnv(scope)
	if err != nil {
		return nil, err
	}
	return cmd, nil
}

func slicesContainsNUL(values []string) bool {
	for _, value := range values {
		if strings.ContainsRune(value, 0) {
			return true
		}
	}
	return false
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (r *Runtime) validSandboxExecutable(executable string) bool {
	if filepath.IsAbs(executable) {
		host, err := r.hostPath(executable)
		return err == nil && r.requireSandboxExecutable(host) == nil
	}
	return filepath.Base(executable) == executable && executable != "." && executable != ".."
}
