package settings

import "testing"

func TestCredentialEnvironmentNamesAndValueRules(t *testing.T) {
	if got := DefaultProviderKeyEnv("lab-1"); got != "CTFAGENT_PROVIDER_LAB_1_API_KEY" {
		t.Fatalf("provider env=%q", got)
	}
	if got := DefaultMCPTokenEnv("ctf-prod"); got != "CTFAGENT_COMPETITION_MCP_CTF_PROD_TOKEN" {
		t.Fatalf("MCP env=%q", got)
	}
	if got := DefaultAPITokenEnv("bench"); got != "CTFAGENT_COMPETITION_API_BENCH_TOKEN" {
		t.Fatalf("API env=%q", got)
	}
	if got := DefaultSDKTokenEnv("local"); got != "CTFAGENT_COMPETITION_SDK_LOCAL_TOKEN" {
		t.Fatalf("SDK env=%q", got)
	}
	t.Setenv("CTF_TEST_BEARER", "Bearer fixture-secret")
	if got, err := ReadEnvSecret("CTF_TEST_BEARER"); err != nil || got != "fixture-secret" {
		t.Fatalf("normalized secret=%q err=%v", got, err)
	}
	t.Setenv("CTF_TEST_BAD_SECRET", "line1\nline2")
	if _, err := ReadEnvSecret("CTF_TEST_BAD_SECRET"); err == nil {
		t.Fatal("multiline secret accepted")
	}
	for _, bad := range []string{"", "1BAD", "bad-name", "bad name"} {
		if _, err := ReadEnvSecret(bad); err == nil {
			t.Fatalf("invalid environment name %q accepted", bad)
		}
	}
}
