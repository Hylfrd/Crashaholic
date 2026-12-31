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
// bubblewrap cannot create mount-point directories below a read-only /usr, so
// the view contains real directories along overlay ancestor paths. Every other
// platform entry is a symlink to /platform/usr. Callers bind-mount overlay
// sources over the pre-created directories in this view.
func buildPlatformView(dataRoot, appRoot string, overlays []Overlay) (string, error) {
	targets := make([]string, 0, len(overlays))
	realDirs := map[string]bool{"usr": true}
	targetSources := make(map[string]string)
	for _, overlay := range overlays {
		if !strings.HasPrefix(overlay.Target, "/usr/") {
			continue
		}
		relative := strings.TrimPrefix(overlay.Target, "/")
		source := filepath.Join(appRoot, filepath.FromSlash(overlay.Source))
		info, err := os.Stat(source)
		if err != nil {
			return "", fmt.Errorf("overlay source %s: %w", overlay.Source, err)
		}
		if info.IsDir() {
			realDirs[relative] = true
		}
		targetSources[relative] = source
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
		info, _ := os.Stat(targetSources[target])
		fmt.Fprintf(hash, "target:%s:%s:%d:%d\n", target, targetSources[target], info.Size(), info.ModTime().UnixNano())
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
		if targetSources[dir] != "" {
			// This complete directory is application-owned and materialized
			// below. Do not seed it with entries from the platform copy.
			continue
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
			if realDirs[child] || targetSources[child] != "" {
				continue
			}
			if err := os.Symlink("/platform/"+child, filepath.Join(destination, entry.Name())); err != nil {
				return "", err
			}
		}
	}
	for target, source := range targetSources {
		if err := materializeOverlay(source, filepath.Join(temp, filepath.FromSlash(target))); err != nil {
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

func materializeOverlay(source, destination string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(source)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
			return err
		}
		return os.Symlink(target, destination)
	}
	if info.IsDir() {
		if err := os.MkdirAll(destination, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := materializeOverlay(filepath.Join(source, entry.Name()), filepath.Join(destination, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("overlay source %s is not a regular file, directory, or symlink", source)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return err
	}
	if err := os.Link(source, destination); err == nil {
		return nil
	}
	file, err := os.Open(source)
	if err != nil {
		return err
	}
	defer file.Close()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, copyErr := out.ReadFrom(file)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
