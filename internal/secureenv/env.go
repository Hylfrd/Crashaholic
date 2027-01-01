package secureenv

import "strings"

// IsSensitive reports whether an environment variable should not be inherited
// by model-controlled or extension subprocesses. A process that genuinely
// needs one credential must receive that single variable explicitly.
func IsSensitive(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if upper == "TOKEN" || upper == "API_KEY" || upper == "SECRET" || upper == "PASSWORD" {
		return true
	}
	for _, suffix := range []string{"_TOKEN", "_API_KEY", "_SECRET", "_PASSWORD", "_PASSWD", "_CREDENTIAL", "_ACCESS_KEY"} {
		if strings.HasSuffix(upper, suffix) {
			return true
		}
	}
	return false
}

func Sanitize(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if IsSensitive(name) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// WithValue replaces one explicitly requested variable after sanitization.
func WithValue(env []string, name, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if key == name {
			continue
		}
		out = append(out, entry)
	}
	return append(out, name+"="+value)
}
