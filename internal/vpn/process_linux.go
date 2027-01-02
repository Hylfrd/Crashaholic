//go:build linux

package vpn

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func processIdentity(pid int) (string, bool) {
	if pid <= 1 {
		return "", false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", false
	}
	text := string(raw)
	end := strings.LastIndexByte(text, ')')
	if end < 0 || end+2 >= len(text) {
		return "", false
	}
	fields := strings.Fields(text[end+1:])
	// After comm, field 3 is state and field 22 is starttime: index 19 here.
	if len(fields) <= 19 || fields[0] == "Z" || fields[0] == "X" {
		return "", false
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return "", false
	}
	return fields[19], true
}

func processMatchesVPN(pid int, configPath string) bool {
	if _, ok := processIdentity(pid); !ok {
		return false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	parts := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	if len(parts) == 0 || filepath.Base(parts[0]) != "openvpn" {
		return false
	}
	found := false
	for index := 0; index+1 < len(parts); index++ {
		if parts[index] == "--config" && parts[index+1] == configPath {
			found = true
			break
		}
	}
	return found
}

func terminateProcess(pid int, configPath string) error {
	if !processMatchesVPN(pid, configPath) {
		if _, alive := processIdentity(pid); !alive {
			return nil
		}
		return errors.New("refusing to signal an unverified process")
	}
	identity, _ := processIdentity(pid)
	signal := func(value syscall.Signal) error {
		err := syscall.Kill(-pid, value)
		if errors.Is(err, syscall.ESRCH) {
			err = syscall.Kill(pid, value)
		}
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	if err := signal(syscall.SIGTERM); err != nil {
		return err
	}
	deadline := time.Now().Add(processStopWindow)
	for time.Now().Before(deadline) {
		current, alive := processIdentity(pid)
		if !alive || current != identity {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := signal(syscall.SIGKILL); err != nil {
		return err
	}
	return nil
}
