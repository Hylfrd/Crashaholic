package settings

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

const (
	credentialEnvelopeVersion = 1
	credentialKeySize         = 32
	maxCredentialStoreBytes   = 4 << 20
)

var credentialStoreMu sync.Mutex

type credentialEnvelope struct {
	Version    int    `json:"version"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

type SecretResolution struct {
	Name   string `json:"name"`
	Value  string `json:"-"`
	Source string `json:"source"`
}

// ResolveSecret uses a non-empty process environment variable first. Missing or
// empty variables fall back to the encrypted project-wide credential store.
func ResolveSecret(root, name string) (SecretResolution, error) {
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
	values, err := readCredentialStore(root)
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
	values, err := readCredentialStore(root)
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
	credentialStoreMu.Lock()
	defer credentialStoreMu.Unlock()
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
	names := map[string]bool{}
	for _, name := range stored {
		names[name] = true
	}
	cfg, err := Load(root)
	if err != nil {
		return nil, err
	}
	for _, name := range cfg.CredentialNames() {
		names[name] = true
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	slices.Sort(sorted)
	out := make([]SecretResolution, 0, len(sorted))
	for _, name := range sorted {
		resolution, err := ResolveSecret(root, name)
		if err != nil {
			return nil, err
		}
		resolution.Value = ""
		out = append(out, resolution)
	}
	return out, nil
}

func readCredentialStore(root string) (map[string]string, error) {
	values := map[string]string{}
	path := filepath.Join(root, "config", "private", "credentials.enc")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return values, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxCredentialStoreBytes {
		return nil, errors.New("加密凭据文件不是普通文件或大小无效")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var envelope credentialEnvelope
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if !decodeCredentialJSON(decoder, &envelope) || envelope.Version != credentialEnvelopeVersion ||
		len(envelope.Nonce) != 12 || len(envelope.Ciphertext) < 16 {
		return nil, errors.New("加密凭据文件格式无效")
	}
	key, err := readCredentialKey(root, false)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("无法初始化凭据解密")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errors.New("无法初始化凭据解密")
	}
	plain, err := aead.Open(nil, envelope.Nonce, envelope.Ciphertext, []byte("ctfagent-credentials-v1"))
	if err != nil {
		return nil, errors.New("加密凭据无法解密或密钥不匹配")
	}
	decoder = json.NewDecoder(strings.NewReader(string(plain)))
	decoder.DisallowUnknownFields()
	if !decodeCredentialJSON(decoder, &values) {
		return nil, errors.New("加密凭据内容无效")
	}
	cleaned := make(map[string]string, len(values))
	for name, value := range values {
		if !ValidEnvName(name) {
			return nil, errors.New("加密凭据包含无效变量名")
		}
		normalized, err := normalizeSecret(name, value)
		if err != nil || normalized == "" {
			return nil, errors.New("加密凭据包含无效值")
		}
		cleaned[name] = normalized
	}
	return cleaned, nil
}

func writeCredentialStore(root string, values map[string]string) error {
	privateDir := filepath.Join(root, "config", "private")
	if info, err := os.Lstat(privateDir); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("凭据目录无效")
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(privateDir, 0700); err != nil {
			return err
		}
	} else {
		return err
	}
	if err := os.Chmod(privateDir, 0700); err != nil {
		return err
	}
	key, err := readCredentialKey(root, true)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(values)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return errors.New("无法初始化凭据加密")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return errors.New("无法初始化凭据加密")
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	envelope := credentialEnvelope{
		Version: credentialEnvelopeVersion, Nonce: nonce,
		Ciphertext: aead.Seal(nil, nonce, plain, []byte("ctfagent-credentials-v1")),
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(privateDir, ".credentials-enc-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err = temp.Chmod(0600); err == nil {
		err = errors.Join(writeAll(temp, raw), temp.Sync())
	}
	err = errors.Join(err, temp.Close())
	if err != nil {
		return err
	}
	return os.Rename(temp.Name(), filepath.Join(privateDir, "credentials.enc"))
}

func readCredentialKey(root string, create bool) ([]byte, error) {
	privateDir := filepath.Join(root, "config", "private")
	path := filepath.Join(privateDir, "credentials.key")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && create {
		if err := os.MkdirAll(privateDir, 0700); err != nil {
			return nil, err
		}
		key := make([]byte, credentialKeySize)
		if _, err := io.ReadFull(rand.Reader, key); err != nil {
			return nil, err
		}
		file, openErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(openErr, os.ErrExist) {
			return readCredentialKey(root, false)
		}
		if openErr != nil {
			return nil, openErr
		}
		err = errors.Join(writeAll(file, key), file.Sync(), file.Close())
		if err != nil {
			return nil, err
		}
		return key, nil
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("加密凭据密钥文件不存在")
		}
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != credentialKeySize {
		return nil, errors.New("加密凭据密钥文件无效")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("加密凭据密钥文件权限无效，需要 0600")
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return key, nil
}

func decodeCredentialJSON(decoder *json.Decoder, out any) bool {
	return decoder.Decode(out) == nil && decoder.Decode(new(any)) == io.EOF
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := writer.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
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
