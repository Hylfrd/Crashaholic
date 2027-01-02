//go:build linux

package vpn

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const vpnProcessHelper = "CTFAGENT_VPN_PROCESS_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(vpnProcessHelper) == "1" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestLinuxProcessIdentityAndTermination(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "openvpn")
	if err := os.Symlink(os.Args[0], binary); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config.ovpn")
	if err := os.WriteFile(config, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "--config", config)
	cmd.Env = append(os.Environ(), vpnProcessHelper+"=1")
	configureProcess(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	pid := cmd.Process.Pid
	identity, ok := processIdentity(pid)
	if !ok || identity == "" {
		t.Fatalf("identity=%q ok=%v", identity, ok)
	}
	if !processMatchesVPN(pid, config) {
		t.Fatal("verified helper was not recognized as openvpn for the expected config")
	}
	if err := terminateProcess(pid, config); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waited:
	case <-time.After(3 * time.Second):
		t.Fatal("verified helper did not terminate")
	}
}
