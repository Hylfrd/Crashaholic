package settings

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var credentialID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

const maxCredentialBytes = 64 << 10

// Credentials are separate from exported profiles. A URL change must not
// silently redirect the old credential to another server.
type credential struct {
	ID       string `json:"id"`
	Endpoint string `json:"endpoint"`
	Key      string `json:"key"`
}

func validAPIKey(key string) bool {
	if key == "" || strings.TrimSpace(key) != key {
		return false
	}
	for i := range key {
		if key[i] < 0x20 || key[i] > 0x7e {
			return false
		}
	}
	return true
}

func credentialDir(root, id string, create bool) (*os.Root, string, error) {
	if !credentialID.MatchString(id) {
		return nil, "", errors.New("无效的提供商 ID")
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, "", err
	}
	for _, child := range []string{"config", "private"} {
		if create {
			if err := dir.Mkdir(child, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				dir.Close()
				return nil, "", err
			}
		}
		info, err := dir.Lstat(child)
		if err != nil {
			dir.Close()
			return nil, "", err
		}
		if !info.IsDir() || (child == "private" && runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
			dir.Close()
			return nil, "", errors.New("请检查 config/private 的目录类型和权限，Linux 需为 0700")
		}
		next, err := dir.OpenRoot(child)
		dir.Close()
		if err != nil {
			return nil, "", err
		}
		dir = next
	}
	name := "provider-" + id + ".json"
	info, err := dir.Lstat(name)
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("提供商凭据必须是普通文件")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		dir.Close()
		return nil, "", err
	}
	return dir, name, nil
}

// SaveCredential replaces a single provider's credential only after the new
// file is complete. On Linux the plaintext file is private to its owner.
func SaveCredential(root, id, endpoint, key string) error {
	if strings.TrimSpace(endpoint) == "" || !validAPIKey(key) {
		return errors.New("请检查提供商地址和 API 密钥格式")
	}
	data, err := json.Marshal(credential{ID: id, Endpoint: endpoint, Key: key})
	if err != nil || len(data) > maxCredentialBytes {
		return errors.New("提供商凭据格式无效或过长")
	}
	dir, name, err := credentialDir(root, id, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	tmp := ".key-" + rand.Text()
	f, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		// Handle-relative replacement can fail with ERROR_INVALID_HANDLE on
		// Windows. Both names are validated leaves in the same private folder.
		return os.Rename(filepath.Join(dir.Name(), tmp), filepath.Join(dir.Name(), name))
	}
	return dir.Rename(tmp, name)
}

// ReadCredential returns an empty key when no local credential has been saved.
func ReadCredential(root, id, endpoint string) (string, error) {
	dir, name, err := credentialDir(root, id, false)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer dir.Close()
	f, err := dir.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return "", errors.New("请检查凭据文件类型和权限，Linux 需为 0600")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxCredentialBytes+1))
	if err != nil {
		return "", err
	}
	var c credential
	if len(b) > maxCredentialBytes || json.Unmarshal(b, &c) != nil || c.ID != id || !validAPIKey(c.Key) {
		return "", errors.New("提供商凭据损坏，请重新设置 API 密钥")
	}
	if c.Endpoint == "" || c.Endpoint != endpoint {
		return "", errors.New("提供商地址或协议已更改，请重新设置或清除旧 API 密钥")
	}
	return c.Key, nil
}

func DeleteCredential(root, id string) error {
	dir, name, err := credentialDir(root, id, false)
	if err == nil {
		defer dir.Close()
		err = dir.Remove(name)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
