//go:build !linux

package hostexec

import (
	"context"
	"errors"
	"os/exec"
)

func Command(context.Context, string, string, ...string) (*exec.Cmd, error) {
	return nil, errors.New("local tool execution requires Linux")
}
