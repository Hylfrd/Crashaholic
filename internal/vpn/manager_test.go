package vpn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func importFixture(t *testing.T) (*Manager, string) {
	t.Helper()
	projectDir := t.TempDir()
	source := filepath.Join(t.TempDir(), "competition.ovpn")
	if err := os.WriteFile(source, []byte(vpnFixture), 0600); err != nil {
		t.Fatal(err)
	}
	manager := Open(projectDir)
	status, err := manager.ImportFile(source, "competition.ovpn")
	if err != nil {
		t.Fatal(err)
	}
	if !status.Configured || status.State != "stopped" || status.SourceName != "competition.ovpn" ||
		status.Config == nil || status.Config.Protocol != "udp" || !status.Config.TLSAuth {
		t.Fatalf("status=%+v", status)
	}
	return manager, projectDir
}

func TestManagerImportIsPrivateAndModelSafe(t *testing.T) {
	manager, projectDir := importFixture(t)
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{
			filepath.Join(projectDir, "vpn"):                0700,
			filepath.Join(projectDir, "vpn", "config.ovpn"): 0600,
			filepath.Join(projectDir, "vpn", "meta.json"):   0600,
			filepath.Join(projectDir, "vpn", "state.json"):  0600,
		} {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != want {
				t.Fatalf("%s mode=%o want=%o err=%v", path, info.Mode().Perm(), want, err)
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join(projectDir, "vpn", "config.ovpn"))
	if err != nil || strings.Contains(string(raw), "ignored source comment") {
		t.Fatalf("private copy err=%v", err)
	}
	out, err := json.Marshal(manager.Status())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"vpn.invalid", "fixture-private-key", "fixture-client", "fixture-ca", "fixture-static-key"} {
		if strings.Contains(string(out), secret) {
			t.Fatalf("model-safe status exposed %q: %s", secret, out)
		}
	}
}

func TestManagerImportReplacesStoppedConfiguration(t *testing.T) {
	manager, _ := importFixture(t)
	source := filepath.Join(t.TempDir(), "replacement.ovpn")
	replaced := strings.Replace(vpnFixture, "proto udp", "proto tcp-client", 1)
	if err := os.WriteFile(source, []byte(replaced), 0600); err != nil {
		t.Fatal(err)
	}
	status, err := manager.ImportFile(source, "replacement.ovpn")
	if err != nil {
		t.Fatal(err)
	}
	if status.Config == nil || status.Config.Protocol != "tcp" || status.SourceName != "replacement.ovpn" {
		t.Fatalf("status=%+v", status)
	}
}

func TestManagerClearsStaleProcessRecord(t *testing.T) {
	manager, _ := importFixture(t)
	meta, err := manager.loadMetadataLocked()
	if err != nil {
		t.Fatal(err)
	}
	stale := processState{
		PID: os.Getpid(), Identity: "definitely-not-this-process", ConfigHash: meta.Summary.SHA256,
		State: "connected", Diagnostic: "stale", StartedMS: time.Now().UnixMilli(),
	}
	if err := writeJSON(manager.statePath, stale); err != nil {
		t.Fatal(err)
	}
	status := manager.Status()
	if status.State != "stopped" || status.PID != 0 || status.Connected || !strings.Contains(status.Diagnostic, "stale") {
		t.Fatalf("status=%+v", status)
	}
	state, err := manager.loadStateLocked()
	if err != nil || state.PID != 0 || state.State != "stopped" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

func TestManagerStartWithoutConfigurationFailsClosed(t *testing.T) {
	manager := Open(t.TempDir())
	status, err := manager.Start()
	if err == nil || status.Configured {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	if runtime.GOOS != "linux" {
		manager, _ = importFixture(t)
		if _, err := manager.Start(); err != ErrUnsupported {
			t.Fatalf("non-Linux start err=%v", err)
		}
	}
}

func TestManagerResolvesProjectBundledOpenVPN(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bundled OpenVPN executable uses Linux permissions")
	}
	root := t.TempDir()
	projectDir := filepath.Join(root, "project", "fixture")
	binary := filepath.Join(root, "openvpn", "bin", "openvpn")
	library := filepath.Join(root, "openvpn", "lib")
	if err := os.MkdirAll(filepath.Dir(binary), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(library, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("fixture"), 0755); err != nil {
		t.Fatal(err)
	}
	manager := Open(projectDir)
	path, libDir, err := manager.resolveExecutable()
	if err != nil || path != binary || libDir != library {
		t.Fatalf("bundled executable path=%q library=%q err=%v", path, libDir, err)
	}
}

func TestOpenVPNBypassesTransparentPublicProxy(t *testing.T) {
	args := strings.Join(openVPNArgs("/project/vpn", "/project/vpn/config.ovpn"), " ")
	for _, want := range []string{
		"--script-security 0",
		"--mark " + ProxyBypassMark,
	} {
		if !strings.Contains(args, want) {
			t.Fatalf("OpenVPN arguments missing %q: %s", want, args)
		}
	}
}
