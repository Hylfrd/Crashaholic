package environment

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const (
	platformVersion  = 1
	platformFileName = "platform.toml"
)

// platformSnapshot is generated from the actual host and consumed only as a
// diagnostic contract. The distributed manifest remains the source of truth
// for registered tools.
type platformSnapshot struct {
	Version    int    `toml:"version"`
	Profile    string `toml:"profile"`
	OSID       string `toml:"os_id"`
	OSVersion  string `toml:"os_version"`
	Kernel     string `toml:"kernel"`
	Arch       string `toml:"arch"`
	AppMount   string `toml:"app_mount"`
	AppRoot    string `toml:"app_root"`
	SystemRoot string `toml:"system_root"`
}

func detectPlatform(dataRoot, expected, appRoot string) (platformSnapshot, error) {
	if runtime.GOOS != "linux" {
		return platformSnapshot{}, errors.New("sandbox platform requires Linux")
	}
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "amd64"
	}
	osRelease, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return platformSnapshot{}, fmt.Errorf("read platform release: %w", err)
	}
	fields := parseOSRelease(string(osRelease))
	if fields["ID"] != "ubuntu" || fields["VERSION_ID"] != "24.04" || runtime.GOARCH != "amd64" {
		return platformSnapshot{}, fmt.Errorf(
			"unsupported platform %s/%s/%s; require Ubuntu 24.04 amd64",
			fields["ID"], fields["VERSION_ID"], runtime.GOARCH,
		)
	}
	const detected = "ubuntu-24.04-amd64"
	if expected != detected {
		return platformSnapshot{}, fmt.Errorf("platform %q is unsupported; require %s", expected, detected)
	}
	for _, path := range []string{
		"/usr/bin/bash",
		"/usr/bin/env",
		"/usr/lib/x86_64-linux-gnu/libc.so.6",
		"/usr/lib64/ld-linux-x86-64.so.2",
	} {
		if _, err := os.Stat(path); err != nil {
			return platformSnapshot{}, fmt.Errorf("platform resource %s: %w", path, err)
		}
	}
	kernel, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return platformSnapshot{}, fmt.Errorf("read platform kernel: %w", err)
	}
	snapshot := platformSnapshot{
		Version:    platformVersion,
		Profile:    detected,
		OSID:       fields["ID"],
		OSVersion:  fields["VERSION_ID"],
		Kernel:     strings.TrimSpace(string(kernel)),
		Arch:       arch,
		AppMount:   "/opt/ctfagent",
		AppRoot:    appRoot,
		SystemRoot: "/",
	}
	if err := writePlatformSnapshot(dataRoot, snapshot); err != nil {
		return platformSnapshot{}, err
	}
	return snapshot, nil
}

func parseOSRelease(input string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(strings.ReplaceAll(input, "\r\n", "\n"), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || key == "" || strings.HasPrefix(key, "#") {
			continue
		}
		if unquoted, err := strconv.Unquote(value); err == nil {
			value = unquoted
		} else {
			value = strings.Trim(value, "'")
		}
		out[key] = value
	}
	return out
}

func writePlatformSnapshot(dataRoot string, snapshot platformSnapshot) error {
	data, err := toml.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("encode platform snapshot: %w", err)
	}
	dir := filepath.Join(dataRoot, "runtime")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create runtime state: %w", err)
	}
	path := filepath.Join(dir, platformFileName)
	if existing, err := os.ReadFile(path); err == nil && string(existing) == string(data) {
		return nil
	}
	temp, err := os.CreateTemp(dir, ".platform-*.toml")
	if err != nil {
		return fmt.Errorf("create platform snapshot: %w", err)
	}
	name := temp.Name()
	defer os.Remove(name)
	if err := temp.Chmod(0600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("publish platform snapshot: %w", err)
	}
	return nil
}
