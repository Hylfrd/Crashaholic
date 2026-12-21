package test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/internal/settings"
)

func TestProviderCredentialLifecycle(t *testing.T) {
	root := t.TempDir()
	const endpoint = "openai|https://example.invalid/v1"
	const id = "lab_1-proxy"
	wantKey := func(want string) {
		t.Helper()
		key, err := settings.ReadCredential(root, id, endpoint)
		if err != nil || key != want {
			t.Fatalf("unexpected stored key, error %v", err)
		}
	}
	wantKey("")
	for _, v := range []string{"fixture-first", "fixture-second"} {
		if err := settings.SaveCredential(root, id, endpoint, v); err != nil {
			t.Fatal(err)
		}
		wantKey(v)
	}
	dir := filepath.Join(root, "config", "private")
	names, err := os.ReadDir(dir)
	if err != nil || len(names) != 1 {
		t.Fatalf("expected a single private file, error %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := names[0].Info()
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("incorrect credential permissions")
		}
	}
	for _, other := range []string{"openai|https://example.invalid/v2", "anthropic|https://example.invalid/v1"} {
		key, err := settings.ReadCredential(root, id, other)
		if err == nil || key != "" || strings.Contains(err.Error(), "fixture-") {
			t.Fatal("credential failed to stay bound to the endpoint")
		}
	}
	for _, bad := range []string{"", " fixture", "fixture\n", "fixture\r\nInjected: x", "fixture\x00", "fixture\x7f"} {
		if err := settings.SaveCredential(root, id, endpoint, bad); err == nil || strings.Contains(err.Error(), "fixture") {
			t.Fatal("invalid API key was accepted or leaked")
		}
	}
	wantKey("fixture-second")
	if err := os.WriteFile(filepath.Join(dir, names[0].Name()), []byte("{fixture-damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if key, err := settings.ReadCredential(root, id, endpoint); key != "" || err == nil || strings.Contains(err.Error(), "fixture") {
		t.Fatal("invalid private file was accepted or echoed")
	}
	for range 2 {
		if err := settings.DeleteCredential(root, id); err != nil {
			t.Fatal(err)
		}
	}
	wantKey("")
}

func TestCredentialPathGuard(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"", "A", "1x", "../other", "lab/path", `a\path`, "a:other", strings.Repeat("a", 65)} {
		if err := settings.SaveCredential(root, id, "endpoint", "fixture"); err == nil {
			t.Errorf("accepted invalid id %q", id)
		}
		if key, err := settings.ReadCredential(root, id, "endpoint"); err == nil || key != "" {
			t.Errorf("read allowed for invalid id %q", id)
		}
		if err := settings.DeleteCredential(root, id); err == nil {
			t.Errorf("delete allowed for invalid id %q", id)
		}
	}
	t.Run("private symlink", func(t *testing.T) {
		if err := os.Mkdir(filepath.Join(root, "config"), 0700); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "config", "private")); err != nil {
			t.Skipf("directory links unavailable: %v", err)
		}
		if err := settings.SaveCredential(root, "demo", "endpoint", "fixture"); err == nil {
			t.Fatal("followed a linked credential directory")
		}
		if files, err := os.ReadDir(outside); err != nil || len(files) != 0 {
			t.Fatal("unexpected file outside private directory")
		}
	})
}
