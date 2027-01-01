package settings

import (
	"errors"
	"os"
	"regexp"
	"strings"
)

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func ValidEnvName(name string) bool {
	return envNamePattern.MatchString(strings.TrimSpace(name))
}

func envID(id string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(id)) {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func DefaultProviderKeyEnv(id string) string {
	return "CTFAGENT_PROVIDER_" + envID(id) + "_API_KEY"
}

func DefaultSearchKeyEnv() string {
	return "CTFAGENT_SEARCH_DEEPSEEK_API_KEY"
}

func DefaultMCPTokenEnv(id string) string {
	return "CTFAGENT_COMPETITION_MCP_" + envID(id) + "_TOKEN"
}

func DefaultAPITokenEnv(id string) string {
	return "CTFAGENT_COMPETITION_API_" + envID(id) + "_TOKEN"
}

func DefaultSDKTokenEnv(id string) string {
	return "CTFAGENT_COMPETITION_SDK_" + envID(id) + "_TOKEN"
}

func ProviderKeyEnv(p Provider, id string) string {
	if name := strings.TrimSpace(p.APIKeyEnv); name != "" {
		return name
	}
	return DefaultProviderKeyEnv(id)
}

func SearchKeyEnv(s SearchConfig) string {
	if name := strings.TrimSpace(s.APIKeyEnv); name != "" {
		return name
	}
	return DefaultSearchKeyEnv()
}

func (p APIConfig) EffectiveTokenEnv(id string) string {
	if name := strings.TrimSpace(p.TokenEnv); name != "" {
		return name
	}
	return DefaultAPITokenEnv(id)
}

func (p SDKConfig) EffectiveTokenEnv(id string) string {
	if name := strings.TrimSpace(p.TokenEnv); name != "" {
		return name
	}
	return DefaultSDKTokenEnv(id)
}

func (c Config) ContestTokenEnv(id string) string {
	server, ok := c.Servers[id]
	if !ok {
		return ""
	}
	if name := strings.TrimSpace(server.TokenEnv); name != "" {
		return name
	}
	return DefaultMCPTokenEnv(id)
}

// ReadEnvSecret is the only credential read path. Empty means the variable is
// not set; there is no private-file fallback.
func ReadEnvSecret(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !ValidEnvName(name) {
		return "", errors.New("凭据环境变量名无效")
	}
	value, ok := os.LookupEnv(name)
	if !ok {
		return "", nil
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if strings.ContainsAny(value, "\r\n\x00") || len(value) > 64<<10 {
		return "", errors.New("环境变量 " + name + " 中的凭据格式无效")
	}
	if len(value) >= 7 && strings.EqualFold(value[:6], "Bearer") && (value[6] == ' ' || value[6] == '\t') {
		value = strings.TrimSpace(value[7:])
	}
	return value, nil
}

func EnvSecretConfigured(name string) bool {
	value, err := ReadEnvSecret(name)
	return err == nil && value != ""
}
