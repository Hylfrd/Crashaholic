//go:build !linux

package runtime

import "os/exec"

// jobTools only registers shell commands on Linux.
func setJobCancellation(*exec.Cmd) {}
