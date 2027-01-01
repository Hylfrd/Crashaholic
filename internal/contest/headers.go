package contest

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

var (
	headerNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)
	headerEnvPattern  = regexp.MustCompile(`^(.*?)(?:\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*))$`)
	envNamePattern    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ValidateHeaderTemplate accepts a header name and a value whose trailing
// variable reference is expanded from the process environment. The literal
// prefix may hold a scheme such as "Bearer " but never the credential itself.
func ValidateHeaderTemplate(name, template string) error {
	if !headerNamePattern.MatchString(name) {
		return errors.New("invalid HTTP header name")
	}
	switch strings.ToLower(name) {
	case "host", "content-length", "transfer-encoding", "connection":
		return errors.New("managed HTTP header cannot be configured")
	}
	template = strings.TrimSpace(template)
	if template == "" || len(template) > 2048 || strings.ContainsAny(template, "\r\n\x00") {
		return errors.New("invalid HTTP header template")
	}
	match := headerEnvPattern.FindStringSubmatch(template)
	if match == nil || strings.ContainsAny(match[1], "\r\n\x00") {
		return errors.New("HTTP header must end with ${ENV_NAME} or $ENV_NAME")
	}
	name = match[2]
	if name == "" {
		name = match[3]
	}
	if !envNamePattern.MatchString(name) {
		return errors.New("invalid HTTP header environment name")
	}
	return nil
}

func HeaderTemplateEnv(template string) (string, error) {
	match := headerEnvPattern.FindStringSubmatch(strings.TrimSpace(template))
	if match == nil || strings.ContainsAny(match[1], "\r\n\x00") {
		return "", errors.New("HTTP header must end with an environment reference")
	}
	name := match[2]
	if name == "" {
		name = match[3]
	}
	if !envNamePattern.MatchString(name) {
		return "", errors.New("invalid HTTP header environment name")
	}
	return name, nil
}

func ResolveHeaderTemplate(template string) (string, error) {
	template = strings.TrimSpace(template)
	match := headerEnvPattern.FindStringSubmatch(template)
	if match == nil {
		return "", errors.New("invalid HTTP header environment template")
	}
	name, err := HeaderTemplateEnv(template)
	if err != nil {
		return "", err
	}
	value, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("environment variable %s is not set", name)
	}
	if strings.ContainsAny(value, "\r\n\x00") {
		return "", fmt.Errorf("environment variable %s contains invalid header bytes", name)
	}
	return ApplyHeaderTemplate(template, value)
}

func ApplyHeaderTemplate(template, value string) (string, error) {
	template = strings.TrimSpace(template)
	match := headerEnvPattern.FindStringSubmatch(template)
	if match == nil || strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\x00\r\n") {
		return "", errors.New("invalid HTTP header value or environment template")
	}
	return match[1] + strings.TrimSpace(value), nil
}
