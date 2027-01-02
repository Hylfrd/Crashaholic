package runtime

import (
	"encoding/json"
	"fmt"
	"strings"
)

// validateEnvironmentIdentity rejects an environment observation that names a
// different challenge. Platform snapshots use one of a small set of stable
// identifier fields; when one is present it must agree with the challenge
// being registered. Environments that do not carry an identifier remain
// valid for manual projects and platforms whose connection payloads are
// deliberately opaque.
func validateEnvironmentIdentity(externalID string, raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return fmt.Errorf("environment 身份校验失败：%w", err)
	}
	canonical := environmentIdentityValues(value, map[string]bool{"unique_code": true})
	if len(canonical) == 0 {
		canonical = environmentIdentityValues(value, map[string]bool{"external_id": true})
	}
	if len(canonical) == 0 {
		canonical = environmentIdentityValues(value, map[string]bool{"slug": true})
	}
	want := strings.TrimSpace(externalID)
	for _, got := range canonical {
		if !strings.EqualFold(strings.TrimSpace(got), want) {
			return fmt.Errorf("environment 属于 %q，与本题 external_id=%q 不匹配；拒绝把其他题的环境写入本题槽位", got, want)
		}
	}
	return nil
}

func environmentIdentityValues(value any, keys map[string]bool) []string {
	var out []string
	var walk func(any, int)
	walk = func(current any, depth int) {
		if depth > 12 {
			return
		}
		switch item := current.(type) {
		case map[string]any:
			for key, child := range item {
				if keys[strings.ToLower(strings.TrimSpace(key))] {
					if text, ok := child.(string); ok && strings.TrimSpace(text) != "" {
						out = append(out, strings.TrimSpace(text))
					}
				}
				walk(child, depth+1)
			}
		case []any:
			for _, child := range item {
				walk(child, depth+1)
			}
		}
	}
	walk(value, 0)
	return out
}
