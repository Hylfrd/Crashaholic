package settings

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	legacyCredentialVersion = 1
	legacyCredentialKeySize = 32
)

type legacyCredentialEnvelope struct {
	Version    int    `json:"version"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

// readLegacyEncryptedCredentialStore exists only to migrate the previous
// single-version on-disk format into plaintext config/credentials.toml.
func readLegacyEncryptedCredentialStore(root string) (map[string]string, bool, error) {
	path := filepath.Join(root, "config", "private", "credentials.enc")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxCredentialStoreBytes {
		return nil, false, errors.New("旧加密凭据文件格式无效")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	var envelope legacyCredentialEnvelope
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&envelope) != nil || decoder.Decode(new(any)) != io.EOF ||
		envelope.Version != legacyCredentialVersion || len(envelope.Nonce) != 12 || len(envelope.Ciphertext) < 16 {
		return nil, false, errors.New("旧加密凭据文件格式无效")
	}
	key, err := os.ReadFile(filepath.Join(root, "config", "private", "credentials.key"))
	if err != nil || len(key) != legacyCredentialKeySize {
		return nil, false, errors.New("旧加密凭据密钥缺失或无效")
	}
	keyInfo, err := os.Stat(filepath.Join(root, "config", "private", "credentials.key"))
	if err != nil || !keyInfo.Mode().IsRegular() ||
		runtime.GOOS != "windows" && keyInfo.Mode().Perm()&0077 != 0 {
		return nil, false, errors.New("旧加密凭据密钥权限无效")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, false, errors.New("旧加密凭据无法解密")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, false, errors.New("旧加密凭据无法解密")
	}
	plain, err := aead.Open(nil, envelope.Nonce, envelope.Ciphertext, []byte("ctfagent-credentials-v1"))
	if err != nil {
		return nil, false, errors.New("旧加密凭据无法解密或密钥不匹配")
	}
	var values map[string]string
	decoder = json.NewDecoder(strings.NewReader(string(plain)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&values) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, false, errors.New("旧加密凭据内容无效")
	}
	for name, value := range values {
		if !ValidEnvName(name) {
			return nil, false, errors.New("旧加密凭据包含无效变量名")
		}
		normalized, err := normalizeSecret(name, value)
		if err != nil || normalized == "" {
			return nil, false, errors.New("旧加密凭据包含无效值")
		}
		values[name] = normalized
	}
	return values, true, nil
}

func removeLegacyEncryptedCredentialStore(root string) {
	private := filepath.Join(root, "config", "private")
	_ = os.Remove(filepath.Join(private, "credentials.enc"))
	_ = os.Remove(filepath.Join(private, "credentials.key"))
}
