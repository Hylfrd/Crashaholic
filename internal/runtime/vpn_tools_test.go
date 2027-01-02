package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

const runtimeVPNFixture = `client
dev tun
proto udp
remote private-vpn.invalid 1194
nobind
persist-key
persist-tun
remote-cert-tls server
cipher aes-128-cbc
auth sha1
data-ciphers aes-128-cbc
<ca>
-----BEGIN CERTIFICATE-----
private-ca-material
-----END CERTIFICATE-----
</ca>
<cert>
-----BEGIN CERTIFICATE-----
private-client-material
-----END CERTIFICATE-----
</cert>
<key>
-----BEGIN PRIVATE KEY-----
private-key-material
-----END PRIVATE KEY-----
</key>
`

func TestVPNToolsAreMainOnlyAndImportWithoutExposingSecrets(t *testing.T) {
	r := adapterTestRuntime(t)
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, candidate := range r.CoreMainTools(main) {
		names[candidate.Name()] = true
	}
	for _, name := range []string{"vpn_import", "vpn_status", "vpn_start", "vpn_stop"} {
		if !names[name] {
			t.Fatalf("Main VPN tool %s is missing", name)
		}
	}
	for _, candidate := range r.CoreRoleTools(project.Session{Role: "solver", ID: "solver-vpn"}) {
		if strings.HasPrefix(candidate.Name(), "vpn_") {
			t.Fatalf("non-Main role received %s", candidate.Name())
		}
	}

	ref, err := r.P.Stage(main, []project.Upload{{Name: "competition.ovpn", Data: []byte(runtimeVPNFixture)}})
	if err != nil {
		t.Fatal(err)
	}
	status, err := r.importProjectVPN(args{"upload_ref": ref})
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-vpn.invalid", "private-ca-material", "private-client-material", "private-key-material"} {
		if strings.Contains(string(out), secret) {
			t.Fatalf("VPN import output exposed %q: %s", secret, out)
		}
	}
	if !strings.Contains(string(out), `"configured":true`) || !strings.Contains(string(out), `"source_name":"competition.ovpn"`) {
		t.Fatalf("VPN import status=%s", out)
	}
	batches, err := r.P.ListUploads(main)
	if err != nil || len(batches) != 1 || !batches[0].Consumed {
		t.Fatalf("VPN upload was not consumed: %+v err=%v", batches, err)
	}
	privateConfig := filepath.Join(r.P.Dir, "vpn", "config.ovpn")
	if info, err := os.Stat(privateConfig); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("private VPN config is missing: %v", err)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(privateConfig); info.Mode().Perm() != 0600 {
			t.Fatalf("VPN config mode=%o", info.Mode().Perm())
		}
	}
	if _, err := r.importProjectVPN(args{"path": "../outside.ovpn"}); err == nil {
		t.Fatal("VPN import accepted traversal")
	}
	if _, err := r.readUploadAttachment(project.Upload{Name: "competition.ovpn", Path: privateConfig}, args{"format": "auto"}); err == nil || !strings.Contains(err.Error(), "vpn_import") {
		t.Fatalf("generic attachment reader did not route VPN config through vpn_import: %v", err)
	}
	if _, err := selectUploads([]project.Upload{{Name: "COMPETITION.OVPN"}}, "*"); err == nil || !strings.Contains(err.Error(), "vpn_import") {
		t.Fatalf("VPN config could be imported as challenge material: %v", err)
	}
}

func TestVPNImportRestrictedProjectIncomingPath(t *testing.T) {
	r := adapterTestRuntime(t)
	outside := filepath.Join(r.P.Dir, "outside.ovpn")
	if err := os.WriteFile(outside, []byte(runtimeVPNFixture), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.importProjectVPN(args{"path": "outside.ovpn"}); err == nil {
		t.Fatal("VPN import accepted a project path outside .incoming")
	}
	incoming := filepath.Join(r.P.Dir, ".incoming", "manual.ovpn")
	if err := os.MkdirAll(filepath.Dir(incoming), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(incoming, []byte(runtimeVPNFixture), 0600); err != nil {
		t.Fatal(err)
	}
	status, err := r.importProjectVPN(args{"path": ".incoming/manual.ovpn"})
	if err != nil || !strings.Contains(marshal(status), `"configured":true`) {
		t.Fatalf("status=%v err=%v", status, err)
	}
}
