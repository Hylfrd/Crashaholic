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

func DefaultProviderBaseURLEnv(id string) string {
	return "CTFAGENT_PROVIDER_" + envID(id) + "_BASE_URL"
}

func DefaultSearchKeyEnv() string {
	return "CTFAGENT_SEARCH_DEEPSEEK_API_KEY"
}

func DefaultMCPTokenEnv(id string) string {
	return "CTFAGENT_COMPETITION_MCP_" + envID(id) + "_TOKEN"
}

func DefaultMCPBaseURLEnv(id string) string {
	return "CTFAGENT_COMPETITION_MCP_" + envID(id) + "_BASE_URL"
}

func DefaultAPITokenEnv(id string) string {
	return "CTFAGENT_COMPETITION_API_" + envID(id) + "_TOKEN"
}

func DefaultAPIBaseURLEnv(id string) string {
	return "CTFAGENT_COMPETITION_API_" + envID(id) + "_BASE_URL"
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

func ProviderBaseURLEnv(p Provider, id string) string {
	if name := strings.TrimSpace(p.BaseURLEnv); name != "" {
		return name
	}
	return DefaultProviderBaseURLEnv(id)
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

func (p APIConfig) EffectiveEndpointEnv(id string) string {
	if name := strings.TrimSpace(p.EndpointEnv); name != "" {
		return name
	}
	return DefaultAPIBaseURLEnv(id)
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

func (c Config) ContestURLEnv(id string) string {
	server, ok := c.Servers[id]
	if !ok {
		return ""
	}
	if name := strings.TrimSpace(server.URLEnv); name != "" {
		return name
	}
	return DefaultMCPBaseURLEnv(id)
}

// ReadEnvSecret reads only the process environment. Runtime configuration uses
// ResolveSecret so an empty or missing variable can fall back to local config.
func ReadEnvSecret(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !ValidEnvName(name) {
		return "", errors.New("凭据环境变量名无效")
	}
	value, ok := os.LookupEnv(name)
	if !ok {
		return "", nil
	}
	return normalizeSecret(name, value)
}

func EnvSecretConfigured(name string) bool {
	value, err := ReadEnvSecret(name)
	return err == nil && value != ""
}
