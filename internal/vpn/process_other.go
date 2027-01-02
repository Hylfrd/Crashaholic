//go:build !linux

package vpn

import "os/exec"

func configureProcess(*exec.Cmd) {}

func processIdentity(int) (string, bool) { return "", false }

func processMatchesVPN(int, string) bool { return false }

func terminateProcess(int, string) error { return ErrUnsupported }
