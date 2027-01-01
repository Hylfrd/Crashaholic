package secureenv

import "testing"

func TestSanitizeRemovesCredentialFamilies(t *testing.T) {
	env := []string{
		"PATH=/bin",
		"CTFAGENT_PROVIDER_OPENAI_API_KEY=secret",
		"BENCHMARK_TOKEN=secret",
		"MY_PASSWORD=secret",
		"SSH_AUTH_SOCK=/tmp/agent.sock",
		"CTFAGENT_BUNDLED_ENV_ROOT=/tools",
	}
	out := Sanitize(env)
	joined := ""
	for _, value := range out {
		joined += value + "\n"
	}
	for _, gone := range []string{"OPENAI_API_KEY", "BENCHMARK_TOKEN", "MY_PASSWORD"} {
		if containsEnv(out, gone) {
			t.Fatalf("sensitive variable survived: %s\n%s", gone, joined)
		}
	}
	for _, kept := range []string{"PATH", "SSH_AUTH_SOCK", "CTFAGENT_BUNDLED_ENV_ROOT"} {
		if !containsEnv(out, kept) {
			t.Fatalf("non-sensitive variable removed: %s", kept)
		}
	}
	with := WithValue(out, "BENCHMARK_TOKEN", "explicit")
	if !containsEnv(with, "BENCHMARK_TOKEN") {
		t.Fatal("explicit token was not injected")
	}
}

func containsEnv(env []string, name string) bool {
	for _, entry := range env {
		if key, _, _ := cutEnv(entry); key == name {
			return true
		}
	}
	return false
}

func cutEnv(entry string) (string, string, bool) {
	for i := range len(entry) {
		if entry[i] == '=' {
			return entry[:i], entry[i+1:], true
		}
	}
	return entry, "", false
}
