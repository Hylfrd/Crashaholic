package vpn

import (
	"strings"
	"testing"
)

const vpnFixture = `# ignored source comment
client
dev tun
proto udp
remote vpn.invalid 1194
resolv-retry infinite
nobind
persist-key
persist-tun
remote-cert-tls server
cipher aes-128-cbc
auth sha1
verb 3
data-ciphers aes-128-cbc
key-direction 1
compat-mode
ignore-unknown-option block-outside-dns
<ca>
-----BEGIN CERTIFICATE-----
fixture-ca
-----END CERTIFICATE-----
</ca>
<cert>
-----BEGIN CERTIFICATE-----
fixture-client
-----END CERTIFICATE-----
</cert>
<key>
-----BEGIN PRIVATE KEY-----
fixture-private-key
-----END PRIVATE KEY-----
</key>
<tls-auth>
-----BEGIN OpenVPN Static key V1-----
fixture-static-key
-----END OpenVPN Static key V1-----
</tls-auth>
`

func TestParseConfigProducesSafeCanonicalCopy(t *testing.T) {
	summary, canonical, err := parseConfig([]byte(vpnFixture))
	if err != nil {
		t.Fatal(err)
	}
	if summary.Protocol != "udp" || summary.RemoteCount != 1 || !summary.CertificateAuth || !summary.TLSAuth ||
		summary.Bytes != int64(len(canonical)) || summary.SHA256 == "" {
		t.Fatalf("summary=%+v len=%d", summary, len(canonical))
	}
	text := string(canonical)
	if strings.Contains(text, "ignored source comment") || !strings.HasPrefix(text, "# ctfagent project VPN client") {
		t.Fatalf("canonical config retained source comments:\n%s", text)
	}
	if !strings.Contains(text, "<tls-auth>") || !strings.Contains(text, "remote-cert-tls server") {
		t.Fatal("canonical config omitted required client material")
	}
}

func TestParseConfigRejectsExecutableAndExternalContent(t *testing.T) {
	for _, directive := range []string{
		"script-security 2", "up /bin/sh", "down /bin/sh", "route-up /bin/sh",
		"plugin /tmp/plugin.so", "management 127.0.0.1 7505", "iproute /bin/false",
		"auth-user-pass credentials.txt", "key /tmp/client.key", "config other.ovpn",
		"log /tmp/openvpn.log", "setenv FOO bar", "unknown-option value",
	} {
		raw := strings.Replace(vpnFixture, "verb 3\n", "verb 3\n"+directive+"\n", 1)
		if _, _, err := parseConfig([]byte(raw)); err == nil {
			t.Fatalf("unsafe directive was accepted: %s", directive)
		}
	}
	for name, raw := range map[string]string{
		"missing certificate":  strings.Replace(vpnFixture, "<cert>\n-----BEGIN CERTIFICATE-----\nfixture-client\n-----END CERTIFICATE-----\n</cert>\n", "", 1),
		"encrypted key":        strings.Replace(vpnFixture, "-----BEGIN PRIVATE KEY-----", "-----BEGIN ENCRYPTED PRIVATE KEY-----", 1),
		"missing server check": strings.Replace(vpnFixture, "remote-cert-tls server\n", "", 1),
		"duplicate key":        vpnFixture + "<key>\n-----BEGIN PRIVATE KEY-----\nsecond\n-----END PRIVATE KEY-----\n</key>\n",
	} {
		if _, _, err := parseConfig([]byte(raw)); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
}
