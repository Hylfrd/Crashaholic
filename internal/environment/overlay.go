package environment

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// buildPlatformView creates a read-only merge view for overlay mount points.
// bubblewrap cannot create a mount-point directory below a read-only /usr, so
// the view contains real directories only along overlay ancestor paths. Every
// other platform entry is a symlink to /platform/usr.
func buildPlatformView(dataRoot, appRoot string, overlays []Overlay) (string, error) {
	targets := make([]string, 0, len(overlays))
	realDirs := map[string]bool{"usr": true}
	targetLinks := make(map[string]string)
	for _, overlay := range overlays {
		if !strings.HasPrefix(overlay.Target, "/usr/") {
			continue
		}
		relative := strings.TrimPrefix(overlay.Target, "/")
		source := filepath.Join(appRoot, filepath.FromSlash(overlay.Source))
		if _, err := os.Stat(source); err != nil {
			return "", fmt.Errorf("overlay source %s: %w", overlay.Source, err)
		}
		targetLinks[relative] = "/opt/ctfagent/" + overlay.Source
		targets = append(targets, relative)
		for parent := filepath.ToSlash(filepath.Dir(relative)); parent != "." && parent != "/"; parent = filepath.ToSlash(filepath.Dir(parent)) {
			realDirs[parent] = true
			if parent == "usr" {
				break
			}
		}
	}
	if len(targets) == 0 {
		return "", nil
	}
	sort.Strings(targets)
	directories := make([]string, 0, len(realDirs))
	for dir := range realDirs {
		directories = append(directories, dir)
	}
	sort.Slice(directories, func(i, j int) bool {
		di := strings.Count(directories[i], "/")
		dj := strings.Count(directories[j], "/")
		if di != dj {
			return di < dj
		}
		return directories[i] < directories[j]
	})

	hash := sha256.New()
	for _, target := range targets {
		fmt.Fprintf(hash, "target:%s:%s\n", target, targetLinks[target])
	}
	for _, dir := range directories {
		fmt.Fprintf(hash, "dir:%s\n", dir)
		host := filepath.Join("/", filepath.FromSlash(dir))
		entries, err := os.ReadDir(host)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("read platform view source %s: %w", host, err)
		}
		for _, entry := range entries {
			fmt.Fprintf(hash, "%s:%s\n", entry.Name(), entry.Type())
		}
	}
	views := filepath.Join(dataRoot, "runtime", "platform-views")
	if err := os.MkdirAll(views, 0700); err != nil {
		return "", err
	}
	final := filepath.Join(views, fmt.Sprintf("%x", hash.Sum(nil)))
	if info, err := os.Stat(filepath.Join(final, "usr")); err == nil && info.IsDir() {
		return filepath.Join(final, "usr"), nil
	}
	temp, err := os.MkdirTemp(views, ".view-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)

	for _, dir := range directories {
		destination := filepath.Join(temp, filepath.FromSlash(dir))
		if err := os.MkdirAll(destination, 0700); err != nil {
			return "", err
		}
		host := filepath.Join("/", filepath.FromSlash(dir))
		entries, err := os.ReadDir(host)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		for _, entry := range entries {
			child := dir + "/" + entry.Name()
			if realDirs[child] || targetLinks[child] != "" {
				continue
			}
			if err := os.Symlink("/platform/"+child, filepath.Join(destination, entry.Name())); err != nil {
				return "", err
			}
		}
	}
	for target, linkTarget := range targetLinks {
		path := filepath.Join(temp, filepath.FromSlash(target))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return "", err
		}
		if err := os.Symlink(linkTarget, path); err != nil {
			return "", err
		}
	}
	if err := os.Rename(temp, final); err != nil {
		if info, statErr := os.Stat(filepath.Join(final, "usr")); statErr == nil && info.IsDir() {
			return filepath.Join(final, "usr"), nil
		}
		return "", err
	}
	return filepath.Join(final, "usr"), nil
}
