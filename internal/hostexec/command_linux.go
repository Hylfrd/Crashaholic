//go:build linux

// Package hostexec runs local tools with the host's files and network.
// Only the session directory may receive tool writes.
package hostexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const child = "--internal-host-command"

// Command prepares a process for Start/Wait. Callers may append explicitly
// authorized environment keys. The helper is PID 1 so canceling its context
// also terminates descendants that started a new process group.
func Command(ctx context.Context, workDir string, executable string, args ...string) (*exec.Cmd, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(workDir) || filepath.Clean(workDir) != workDir || workDir == "/" {
		return nil, errors.New("expected an absolute session work directory")
	}
	if real, err := filepath.EvalSymlinks(workDir); err != nil || real != workDir {
		return nil, errors.New("invalid session work directory")
	}
	bin, err := exec.LookPath(executable)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(bin) {
		return nil, errors.New("local tool needs an absolute path or a command on PATH")
	}
	cmd := exec.CommandContext(ctx, "/proc/self/exe", append([]string{child, workDir, bin}, args...)...)
	cmd.Dir = workDir
	// Keep user-installed toolchains discoverable without copying the
	// supervisor's provider and contest credentials into every process.
	cmd.Env = []string{
		"CTF_WORK_DIR=" + workDir,
		"HOME=" + filepath.Join(workDir, ".home"),
		"TMPDIR=" + filepath.Join(workDir, ".tmp"),
		"XDG_CACHE_HOME=" + filepath.Join(workDir, ".cache"),
		"XDG_RUNTIME_DIR=" + filepath.Join(workDir, ".run"),
		"PYTHONDONTWRITEBYTECODE=1",
	}
	for _, k := range []string{"USER", "LOGNAME", "PATH", "LANG", "LC_ALL", "TZ", "JAVA_HOME", "VIRTUAL_ENV", "PYTHONPATH", "GOROOT", "GOPATH", "CARGO_HOME", "RUSTUP_HOME", "ANDROID_HOME", "ANDROID_SDK_ROOT", "DOTNET_ROOT", "LD_LIBRARY_PATH"} {
		if value, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+value)
		}
	}
	uid, gid := os.Getuid(), os.Getgid()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 unix.CLONE_NEWUSER | unix.CLONE_NEWNS | unix.CLONE_NEWPID,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}},
		GidMappingsEnableSetgroups: false,
		AmbientCaps:                []uintptr{unix.CAP_SYS_ADMIN, unix.CAP_SETPCAP},
		Setsid:                     true, Pdeathsig: syscall.SIGKILL,
	}
	return cmd, nil
}

func init() {
	if len(os.Args) < 4 || os.Args[1] != child {
		return
	}
	runtime.LockOSThread()
	if os.Getpid() != 1 {
		os.Exit(126)
	}
	if err := prepare(os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "cannot enforce session write limits:", err)
		os.Exit(126)
	}
	if err := unix.Exec(os.Args[3], os.Args[3:], os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, "cannot run local tool:", err)
		os.Exit(126)
	}
}

func prepare(work string) error {
	// Re-check after exec, before granting writes to ".". A renamed cwd or a
	// link swapped in since Command must not redirect the writable mount.
	if cwd, err := unix.Getwd(); err != nil || cwd != work || work == "/" {
		return errors.New("session work directory changed")
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("private mount changes: %w", err)
	}
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("process table: %w", err)
	}
	// Preserve a detached writable reference to the current directory.
	// All original host paths stay readable at their usual absolute locations.
	fd, err := unix.OpenTree(unix.AT_FDCWD, ".", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return fmt.Errorf("session mount: %w", err)
	}
	defer unix.Close(fd)
	ro := &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY}
	if err := unix.MountSetattr(unix.AT_FDCWD, "/", unix.AT_RECURSIVE, ro); err != nil {
		return fmt.Errorf("host read-only mounts: %w", err)
	}
	if err := unix.MoveMount(fd, "", unix.AT_FDCWD, ".", unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
		return fmt.Errorf("enable session writes: %w", err)
	}
	if err := unix.Chdir(work); err != nil {
		return err
	}
	aliases := map[string]string{
		".tmp": "/tmp", ".var-tmp": "/var/tmp",
		".run": fmt.Sprintf("/run/user/%d", os.Getuid()),
	}
	for _, name := range []string{".research", "cmd-output", "uploads", ".home", ".cache", ".tmp", ".var-tmp", ".run"} {
		if err := os.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if fi, err := os.Lstat(name); err != nil || !fi.IsDir() {
			return fmt.Errorf("invalid session directory %s", name)
		}
		if name == ".home" || name == ".cache" {
			continue
		}
		if target := aliases[name]; target != "" {
			if err := mapRuntimeDir(work, name, target); err != nil {
				return fmt.Errorf("session runtime %s: %w", target, err)
			}
			continue
		}
		if err := unix.Mount(name, name, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("reserve %s: %w", name, err)
		}
		if err := unix.MountSetattr(unix.AT_FDCWD, name, unix.AT_RECURSIVE, ro); err != nil {
			return fmt.Errorf("protect %s: %w", name, err)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	const noRootLocked = 3
	if err := unix.Prctl(unix.PR_SET_SECUREBITS, noRootLocked, 0, 0, 0); err != nil {
		return err
	}
	// No namespace setup capability may reach the actual command.
	var caps [2]unix.CapUserData
	return unix.Capset(&unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}, &caps[0])
}

// Programs that ignore TMPDIR or XDG_RUNTIME_DIR still write inside the
// session. Do not hide a workspace created under a temporary directory.
func mapRuntimeDir(work, name, target string) error {
	if work == target || strings.HasPrefix(work, target+"/") {
		return nil
	}
	if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
		// A headless host need not have a login runtime directory.
		return nil
	} else if err != nil {
		return err
	}
	// Pin the directory without following a link swapped in by another job.
	fd, err := unix.OpenTree(unix.AT_FDCWD, name, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.MoveMount(fd, "", unix.AT_FDCWD, target, unix.MOVE_MOUNT_F_EMPTY_PATH)
}
