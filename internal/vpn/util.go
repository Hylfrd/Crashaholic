package vpn

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func writeJSON(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writePrivateFile(path, append(raw, '\n'))
}

func writePrivateFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".vpn-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err = temp.Chmod(0600); err == nil {
		_, err = temp.Write(data)
	}
	if err == nil {
		err = temp.Sync()
	}
	err = errors.Join(err, temp.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return os.Chmod(path, 0600)
	}
	return nil
}

func logContains(path, marker string) bool {
	raw, err := readLogTail(path)
	return err == nil && strings.Contains(raw, marker)
}

func shortDiagnostic(logPath string, waitErr error) string {
	raw, _ := readLogTail(logPath)
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "permission denied") || strings.Contains(lower, "cap_net_admin"):
		return "insufficient privileges; root or CAP_NET_ADMIN is required"
	case strings.Contains(lower, "cannot open tun/tap") || strings.Contains(lower, "cannot open tun") || strings.Contains(lower, "tun device"):
		return "TUN device is unavailable"
	case strings.Contains(lower, "options error"):
		return "OpenVPN rejected the imported configuration"
	case strings.Contains(lower, "exiting due to fatal error"):
		return "OpenVPN exited after a fatal error"
	case waitErr != nil:
		return "OpenVPN exited before tunnel initialization"
	default:
		return "OpenVPN stopped"
	}
}

func readLogTail(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("OpenVPN log is not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	start := info.Size() - maxLogBytes
	if start < 0 {
		start = 0
	}
	raw := make([]byte, info.Size()-start)
	if _, err := file.ReadAt(raw, start); err != nil && len(raw) != 0 {
		return "", err
	}
	return string(raw), nil
}
