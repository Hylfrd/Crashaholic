package settings

import (
	"errors"
	"os"
	"strings"
)

// ResolveConfigValue applies the same environment-first priority to ordinary
// configuration values such as base URLs. Empty environment variables fall
// back to the profile-local value.
func ResolveConfigValue(envName, configured string) (SecretResolution, error) {
	envName = strings.TrimSpace(envName)
	if !ValidEnvName(envName) {
		return SecretResolution{}, errors.New("环境变量名无效")
	}
	if value, ok := os.LookupEnv(envName); ok && strings.TrimSpace(value) != "" {
		value, err := normalizeConfigValue(envName, value)
		if err != nil {
			return SecretResolution{}, err
		}
		return SecretResolution{Name: envName, Value: value, Source: "env"}, nil
	}
	if value := strings.TrimSpace(configured); value != "" {
		value, err := normalizeConfigValue(envName, value)
		if err != nil {
			return SecretResolution{}, err
		}
		return SecretResolution{Name: envName, Value: value, Source: "config"}, nil
	}
	return SecretResolution{Name: envName, Source: "missing"}, nil
}

func normalizeConfigValue(name, value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.ContainsAny(value, "\r\n\x00") || len(value) > 64<<10 {
		return "", errors.New("环境变量 " + name + " 中的配置值格式无效")
	}
	return value, nil
}
