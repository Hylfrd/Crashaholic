package runtime

import "testing"

func TestSandboxProxyKeepsAutomaticVPNOnDirectRoute(t *testing.T) {
	const proxy = "http://127.0.0.1:10808"
	if got := sandboxProxyFor("auto", true, proxy); got != "" {
		t.Fatalf("automatic VPN project received public proxy %q", got)
	}
	for _, test := range []struct {
		mode          string
		vpnConfigured bool
	}{
		{"auto", false},
		{"manual", true},
		{"manual", false},
	} {
		if got := sandboxProxyFor(test.mode, test.vpnConfigured, " "+proxy+" "); got != proxy {
			t.Fatalf("mode=%s vpn=%v proxy=%q", test.mode, test.vpnConfigured, got)
		}
	}
}
