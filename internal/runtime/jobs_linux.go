package runtime

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Stop pipelines and ordinary background children on timeout or task_stop.
func setJobCancellation(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
