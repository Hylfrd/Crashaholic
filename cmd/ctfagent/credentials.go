package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"golang.org/x/term"
)

func runCredentials(cfg settings.Config, args []string, stdin *os.File, stderr io.Writer, out *json.Encoder) error {
	if len(args) < 2 {
		return errors.New("usage: credentials list | credentials set NAME | credentials remove NAME")
	}
	switch args[1] {
	case "list":
		if len(args) != 2 {
			return errors.New("usage: credentials list")
		}
		statuses, err := settings.CredentialStatuses(cfg.Root)
		if err != nil {
			return err
		}
		return out.Encode(map[string]any{"credentials": statuses})
	case "set":
		if len(args) != 3 || !settings.ValidEnvName(args[2]) {
			return errors.New("usage: credentials set VALID_ENV_NAME")
		}
		value, err := readCredentialValue(stdin, stderr, args[2])
		if err != nil {
			return err
		}
		if err := settings.SetCredential(cfg.Root, args[2], value); err != nil {
			return err
		}
		return out.Encode(map[string]any{"name": args[2], "stored": true, "storage": "encrypted_config"})
	case "remove":
		if len(args) != 3 || !settings.ValidEnvName(args[2]) {
			return errors.New("usage: credentials remove VALID_ENV_NAME")
		}
		removed, err := settings.DeleteCredential(cfg.Root, args[2])
		if err != nil {
			return err
		}
		return out.Encode(map[string]any{"name": args[2], "removed": removed})
	default:
		return errors.New("usage: credentials list | credentials set NAME | credentials remove NAME")
	}
}

func readCredentialValue(stdin *os.File, stderr io.Writer, name string) (string, error) {
	var raw []byte
	if term.IsTerminal(int(stdin.Fd())) {
		if _, err := fmt.Fprintf(stderr, "输入 %s 的凭据（输入不会回显）：", name); err != nil {
			return "", err
		}
		value, err := term.ReadPassword(int(stdin.Fd()))
		_, _ = fmt.Fprintln(stderr)
		if err != nil {
			return "", errors.New("无法读取凭据输入")
		}
		raw = value
	} else {
		value, err := io.ReadAll(io.LimitReader(stdin, 64<<10+1))
		if err != nil {
			return "", errors.New("无法读取凭据输入")
		}
		if len(value) > 64<<10 {
			return "", errors.New("凭据输入超过 64 KiB")
		}
		raw = value
	}
	value := strings.TrimSpace(string(raw))
	if value == "" {
		return "", errors.New("凭据输入为空")
	}
	return value, nil
}
