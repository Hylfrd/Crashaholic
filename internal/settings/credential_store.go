package settings

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/pelletier/go-toml/v2"
)

const maxCredentialStoreBytes = 4 << 20

var credentialStoreMu sync.Mutex

type credentialDocument struct {
	Credentials map[string]string `toml:"credentials"`
}

type SecretResolution struct {
	Name   string `json:"name"`
	Value  string `json:"-"`
	Source string `json:"source"`
}

// ResolveSecret uses a non-empty process environment variable first. Missing or
// empty variables fall back to the project's plaintext local credentials file.
func ResolveSecret(root, name string) (SecretResolution, error) {
	return resolveConfiguredSecret(root, name, "")
}

// ResolveConfiguredSecret is ResolveSecret with an explicit value from the
// owning profile as the second fallback.
func ResolveConfiguredSecret(root, name, configured string) (SecretResolution, error) {
	return resolveConfiguredSecret(root, name, configured)
}

func resolveConfiguredSecret(root, name, configured string) (SecretResolution, error) {
	name = strings.TrimSpace(name)
	if !ValidEnvName(name) {
		return SecretResolution{}, errors.New("凭据名称无效")
	}
	if value, ok := os.LookupEnv(name); ok && strings.TrimSpace(value) != "" {
		normalized, err := normalizeSecret(name, value)
		if err != nil {
			return SecretResolution{}, err
		}
		return SecretResolution{Name: name, Value: normalized, Source: "env"}, nil
	}
	if strings.TrimSpace(configured) != "" {
		normalized, err := normalizeSecret(name, configured)
		if err != nil {
			return SecretResolution{}, err
		}
		if normalized != "" {
			return SecretResolution{Name: name, Value: normalized, Source: "config"}, nil
		}
	}
	if strings.TrimSpace(root) == "" {
		return SecretResolution{Name: name, Source: "missing"}, nil
	}
	values, err := readCredentialStore(root)
	if err != nil {
		return SecretResolution{}, err
	}
	if value := strings.TrimSpace(values[name]); value != "" {
		normalized, err := normalizeSecret(name, value)
		if err != nil {
			return SecretResolution{}, err
		}
		return SecretResolution{Name: name, Value: normalized, Source: "config"}, nil
	}
	return SecretResolution{Name: name, Source: "missing"}, nil
}

func SetCredential(root, name, value string) error {
	name = strings.TrimSpace(name)
	if !ValidEnvName(name) {
		return errors.New("凭据名称无效")
	}
	normalized, err := normalizeSecret(name, value)
	if err != nil || normalized == "" {
		return errors.New("凭据值不能为空且格式必须有效")
	}
	if strings.TrimSpace(root) == "" {
		return errors.New("凭据根目录不能为空")
	}
	credentialStoreMu.Lock()
	defer credentialStoreMu.Unlock()
	values, err := readCredentialStoreLocked(root)
	if err != nil {
		return err
	}
	values[name] = normalized
	return writeCredentialStore(root, values)
}

func DeleteCredential(root, name string) (bool, error) {
	name = strings.TrimSpace(name)
	if !ValidEnvName(name) {
		return false, errors.New("凭据名称无效")
	}
	if strings.TrimSpace(root) == "" {
		return false, errors.New("凭据根目录不能为空")
	}
	credentialStoreMu.Lock()
	defer credentialStoreMu.Unlock()
	values, err := readCredentialStoreLocked(root)
	if err != nil {
		return false, err
	}
	if _, ok := values[name]; !ok {
		return false, nil
	}
	delete(values, name)
	if err := writeCredentialStore(root, values); err != nil {
		return false, err
	}
	return true, nil
}

func StoredCredentialNames(root string) ([]string, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("凭据根目录不能为空")
	}
	values, err := readCredentialStore(root)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

func (c Config) CredentialNames() []string {
	var names []string
	for id, profile := range c.Providers {
		names = append(names, ProviderKeyEnv(profile, id))
	}
	names = append(names, SearchKeyEnv(c.Search))
	for id := range c.Servers {
		names = append(names, c.ContestTokenEnv(id))
	}
	for id, profile := range c.APIs {
		names = append(names, profile.EffectiveTokenEnv(id))
	}
	for id, profile := range c.SDKs {
		names = append(names, profile.EffectiveTokenEnv(id))
	}
	for _, tool := range c.Tools.List {
		if tool.TokenEnv != "" {
			names = append(names, tool.TokenEnv)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func CredentialStatuses(root string) ([]SecretResolution, error) {
	stored, err := StoredCredentialNames(root)
	if err != nil {
		return nil, err
	}
	resolved := map[string]SecretResolution{}
	add := func(resolution SecretResolution) {
		resolution.Value = ""
		resolved[resolution.Name] = resolution
	}
	for _, name := range stored {
		resolution, err := ResolveSecret(root, name)
		if err != nil {
			return nil, err
		}
		add(resolution)
	}
	cfg, err := Load(root)
	if err != nil {
		return nil, err
	}
	for id := range cfg.Providers {
		resolution, err := cfg.ProviderKeyResolution(id)
		if err != nil {
			return nil, err
		}
		add(resolution)
	}
	for id := range cfg.Servers {
		resolution, err := cfg.ContestTokenResolution(id)
		if err != nil {
			return nil, err
		}
		add(resolution)
	}
	for id := range cfg.APIs {
		resolution, err := cfg.APIToken(id)
		if err != nil {
			return nil, err
		}
		add(resolution)
	}
	for _, name := range cfg.CredentialNames() {
		if _, ok := resolved[name]; ok {
			continue
		}
		resolution, err := ResolveSecret(root, name)
		if err != nil {
			return nil, err
		}
		add(resolution)
	}
	sorted := make([]string, 0, len(resolved))
	for name := range resolved {
		sorted = append(sorted, name)
	}
	slices.Sort(sorted)
	out := make([]SecretResolution, 0, len(sorted))
	for _, name := range sorted {
		out = append(out, resolved[name])
	}
	return out, nil
}

func readCredentialStore(root string) (map[string]string, error) {
	credentialStoreMu.Lock()
	defer credentialStoreMu.Unlock()
	return readCredentialStoreLocked(root)
}

func readCredentialStoreLocked(root string) (map[string]string, error) {
	path := filepath.Join(root, "config", "credentials.toml")
	values, exists, err := loadCredentialDocument(path)
	if err != nil || exists {
		return values, err
	}
	legacy, legacyExists, err := readLegacyEncryptedCredentialStore(root)
	if err != nil || !legacyExists {
		return map[string]string{}, err
	}
	if err := writeCredentialStore(root, legacy); err != nil {
		return nil, err
	}
	removeLegacyEncryptedCredentialStore(root)
	return legacy, nil
}

func loadCredentialDocument(path string) (map[string]string, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxCredentialStoreBytes {
		return nil, false, errors.New("凭据配置文件不是普通文件或大小无效")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, false, errors.New("凭据配置文件权限无效，需要 0600")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	var document credentialDocument
	if err := toml.NewDecoder(strings.NewReader(string(raw))).DisallowUnknownFields().Decode(&document); err != nil {
		return nil, false, errors.New("凭据配置文件格式无效")
	}
	if document.Credentials == nil {
		document.Credentials = map[string]string{}
	}
	for name, value := range document.Credentials {
		if !ValidEnvName(name) {
			return nil, false, errors.New("凭据配置文件包含无效变量名")
		}
		normalized, err := normalizeSecret(name, value)
		if err != nil || normalized == "" {
			return nil, false, errors.New("凭据配置文件包含无效值")
		}
		document.Credentials[name] = normalized
	}
	return document.Credentials, true, nil
}

func writeCredentialStore(root string, values map[string]string) error {
	dir := filepath.Join(root, "config")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	raw, err := toml.Marshal(credentialDocument{Credentials: values})
	if err != nil || len(raw) > maxCredentialStoreBytes {
		return errors.New("凭据配置文件过大或格式无效")
	}
	file, err := os.CreateTemp(dir, ".credentials-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0600); err == nil {
		_, err = file.Write(raw)
		if err == nil {
			err = file.Sync()
		}
	}
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, "credentials.toml"))
}

func normalizeSecret(name, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if strings.ContainsAny(value, "\r\n\x00") || len(value) > 64<<10 {
		return "", fmt.Errorf("环境变量 %s 中的凭据格式无效", name)
	}
	if len(value) >= 7 && strings.EqualFold(value[:6], "Bearer") && (value[6] == ' ' || value[6] == '\t') {
		value = strings.TrimSpace(value[7:])
	}
	return value, nil
}
