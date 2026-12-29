// Package environment loads one fixed, self-contained runtime environment.
// It never searches the host PATH: every executable is registered by the
// environment manifest or resolved inside the manifest's mounted rootfs.
package environment

import (
	"context"
	"errors"
	"fmt"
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
	manifestVer  = 1
)

type manifest struct {
	Version  int               `toml:"version"`
	RootFS   string            `toml:"rootfs,omitempty"`
	Launcher string            `toml:"launcher,omitempty"`
	Sandbox  bool              `toml:"sandbox"`
	Shell    string            `toml:"shell"`
	Python   string            `toml:"python"`
	Path     []string          `toml:"path"`
	Vars     map[string]string `toml:"vars,omitempty"`
}

// Runtime is the resolved environment used by shell and stdio MCP processes.
type Runtime struct {
	Dir      string
	RootFS   string
	Launcher string
	Sandbox  bool
	Shell    string
	Python   string
	Path     []string
	Vars     map[string]string
}

// Scope identifies the only host directory visible read-write in a sandbox.
type Scope struct {
	ProjectDir string
	WorkDir    string
	SourceDir  string
	SharedDir  string
}

// Load reads a manifest from dataRoot/configured and validates every
// registered executable before a project starts.
func Load(dataRoot, configured string) (*Runtime, error) {
	configured = strings.TrimSpace(configured)
	if configured == "" {
		return nil, errors.New("runtime environment is not configured")
	}
	dir := configured
	if !filepath.IsAbs(dir) {
		if !filepath.IsLocal(dir) {
			return nil, errors.New("runtime environment path escapes the data root")
		}
		dir = filepath.Join(dataRoot, dir)
	}
	var err error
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
		Dir: dir, Sandbox: raw.Sandbox, Shell: raw.Shell, Python: raw.Python,
		Path: append([]string(nil), raw.Path...), Vars: make(map[string]string, len(raw.Vars)),
	}
	for key, value := range raw.Vars {
		if !validEnvKey(key) || strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("runtime environment variable %q is invalid", key)
		}
		switch key {
		case "PATH", "HOME", "TMPDIR", "SHELL":
			return nil, fmt.Errorf("runtime environment variable %q is managed by the runtime", key)
		}
		r.Vars[key] = value
	}
	if r.Sandbox {
		if raw.RootFS == "" || raw.Launcher == "" {
			return nil, errors.New("sandboxed runtime requires rootfs and launcher")
		}
		if !filepath.IsAbs(raw.Launcher) {
			return nil, errors.New("sandbox launcher must be an absolute path")
		}
		if !filepath.IsLocal(raw.RootFS) {
			return nil, errors.New("sandbox rootfs must stay inside the environment directory")
		}
		r.RootFS = filepath.Join(dir, raw.RootFS)
		r.Launcher = filepath.Clean(raw.Launcher)
		if err := requireExecutable(r.Launcher); err != nil {
			return nil, fmt.Errorf("sandbox launcher: %w", err)
		}
		if info, err := os.Lstat(r.RootFS); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("sandbox rootfs is invalid")
		}
		for _, entry := range []string{r.Shell, r.Python} {
			host, err := r.hostPath(entry)
			if err != nil {
				return nil, err
			}
			if err := requireExecutable(host); err != nil {
				return nil, fmt.Errorf("runtime executable %q: %w", entry, err)
			}
		}
		for _, entry := range r.Path {
			if !filepath.IsAbs(entry) || filepath.Clean(entry) != entry || entry == "/" {
				return nil, fmt.Errorf("runtime PATH entry %q must be an absolute directory", entry)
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

func (r *Runtime) hostPath(inner string) (string, error) {
	if !filepath.IsAbs(inner) {
		return "", fmt.Errorf("sandbox path %q is not absolute", inner)
	}
	clean := filepath.Clean(inner)
	host := filepath.Join(r.RootFS, strings.TrimPrefix(clean, string(filepath.Separator)))
	inside, err := filepath.Rel(r.RootFS, host)
	if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("sandbox path %q escapes the rootfs", inner)
	}
	return host, nil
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
			return requireExecutable(host)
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

// Env builds a complete allowlisted environment. It does not inherit any
// variable from the service process.
func (r *Runtime) Env(workDir, sourceDir, sharedDir string) []string {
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

// Command starts executable inside the configured rootfs. The current project
// directory is mounted at the same absolute path; everything else from the
// host is absent. Network access is intentionally shared.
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
	for _, dir := range []string{
		filepath.Join(workDir, ".home"),
		filepath.Join(workDir, ".tmp"),
		filepath.Join(workDir, ".cache"),
	} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	env := r.Env(workDir, scope.SourceDir, scope.SharedDir)
	if !r.Sandbox {
		cmd := exec.CommandContext(ctx, executable, args...)
		cmd.Dir = workDir
		cmd.Env = env
		return cmd, nil
	}
	if !r.validSandboxExecutable(executable) {
		return nil, errors.New("runtime executable is outside the sandbox rootfs")
	}
	// Bubblewrap cannot create a bind target below the read-only rootfs. The
	// host runtime reserves only an empty mount-point directory with the same
	// absolute name; project contents are mounted over it for this process.
	projectMount, err := r.hostPath(projectDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(projectMount, 0700); err != nil {
		return nil, err
	}
	bwrap := []string{
		"--die-with-parent", "--new-session",
		"--unshare-user", "--unshare-pid", "--unshare-uts", "--unshare-ipc",
		"--ro-bind", r.RootFS, "/",
		"--dev-bind", "/dev", "/dev",
		"--proc", "/proc",
		"--ro-bind", "/sys", "/sys",
		"--ro-bind", "/etc/resolv.conf", "/etc/resolv.conf",
		"--ro-bind", "/etc/hosts", "/etc/hosts",
		"--tmpfs", "/run",
		"--bind", projectDir, projectDir,
		"--chdir", workDir,
		"--",
		executable,
	}
	bwrap = append(bwrap, args...)
	cmd := exec.CommandContext(ctx, r.Launcher, bwrap...)
	// Bubblewrap passes this allowlisted environment to the child. It does not
	// receive the supervisor's PATH, model keys, or contest credentials.
	cmd.Env = env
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
		_, err := r.hostPath(executable)
		return err == nil
	}
	return filepath.Base(executable) == executable && executable != "." && executable != ".."
}
