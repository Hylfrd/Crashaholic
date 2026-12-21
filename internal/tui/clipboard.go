package tui

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"io"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

// Use a one-byte type tag and a binary stdout stream. No clipboard data
// is interpreted by PowerShell or interpolated into command arguments.
const clipboardPS = `
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$outStream = [Console]::OpenStandardOutput()
if ([Windows.Forms.Clipboard]::ContainsFileDropList()) {
    $outStream.WriteByte(70)
    $data = [Text.Encoding]::UTF8.GetBytes(([Windows.Forms.Clipboard]::GetFileDropList() -join [Environment]::NewLine))
} elseif ([Windows.Forms.Clipboard]::ContainsImage()) {
    $image = [Windows.Forms.Clipboard]::GetImage()
    $buffer = [IO.MemoryStream]::new()
    try {
        $image.Save($buffer, [Drawing.Imaging.ImageFormat]::Png)
        $outStream.WriteByte(80)
        $buffer.Position = 0
        $buffer.CopyTo($outStream)
    } finally {
        $image.Dispose()
        $buffer.Dispose()
    }
    exit 0
} elseif ([Windows.Forms.Clipboard]::ContainsText()) {
    $outStream.WriteByte(84)
    $data = [Text.Encoding]::UTF8.GetBytes([Windows.Forms.Clipboard]::GetText())
} else { exit 0 }
$outStream.Write($data, 0, $data.Length)
`

const clipMax = 32 << 20

// Pipe the selection over stdin, never through the command line.
func copyText(ctx context.Context, text string) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" || os.Getenv("WSL_DISTRO_NAME") != "" || os.Getenv("WSL_INTEROP") != "" {
		if exe, err := exec.LookPath("powershell.exe"); err == nil {
			cmd = exec.CommandContext(ctx, exe, "-NoProfile", "-NonInteractive", "-STA", "-Command", `
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
$reader = [IO.StreamReader]::new([Console]::OpenStandardInput(),[Text.Encoding]::UTF8)
[Windows.Forms.Clipboard]::SetText($reader.ReadToEnd())
`)
		}
	}
	if cmd == nil {
		if _, err := exec.LookPath("wl-copy"); err == nil && os.Getenv("WAYLAND_DISPLAY") != "" {
			cmd = exec.CommandContext(ctx, "wl-copy", "--type", "text/plain;charset=utf-8")
		} else {
			cmd = exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-in")
		}
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func clipOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = pipe.Close() })
	defer stop()
	data, err := io.ReadAll(io.LimitReader(pipe, clipMax+1))
	if len(data) > clipMax || err != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return nil, errors.New("剪贴板读取已取消或超时")
	}
	if len(data) > clipMax {
		return nil, errors.New("剪贴板内容超过 32 MiB，请改用文件路径")
	}
	if err != nil {
		return nil, err
	}
	if waitErr != nil {
		return nil, errors.New("剪贴板读取失败，请检查终端和桌面连接")
	}
	return data, nil
}

func readClipboard(ctx context.Context) (paths []string, png []byte, text string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if runtime.GOOS == "windows" || os.Getenv("WSL_DISTRO_NAME") != "" || os.Getenv("WSL_INTEROP") != "" {
		if exe, e := exec.LookPath("powershell.exe"); e == nil {
			data, e := clipOutput(ctx, exe, "-NoLogo", "-NoProfile", "-NonInteractive", "-STA", "-Command", clipboardPS)
			if e != nil {
				return nil, nil, "", e
			}
			if len(data) > 0 {
				return decodeClip(data[0], data[1:])
			}
		}
	}
	for _, name := range []string{"wl-paste", "xclip"} {
		if _, e := exec.LookPath(name); e != nil {
			continue
		}
		list := []string{"--list-types"}
		fetch := []string{"--no-newline", "--type"}
		if name == "xclip" {
			fetch = []string{"-selection", "clipboard", "-out", "-target"}
			list = append(fetch, "TARGETS")
		}
		types, e := clipOutput(ctx, name, list...)
		if e != nil {
			err = e
			continue
		}
		available := make(map[string]string)
		for _, mime := range strings.Fields(string(types)) {
			available[strings.ToLower(mime)] = mime
		}
		for _, offer := range []struct {
			mime string
			kind byte
		}{
			{"text/uri-list", 'U'}, {"image/png", 'P'}, {"text/plain;charset=utf-8", 'T'}, {"UTF8_STRING", 'T'}, {"text/plain", 'T'}, {"STRING", 'T'},
		} {
			mime, ok := available[strings.ToLower(offer.mime)]
			if !ok {
				continue
			}
			data, e := clipOutput(ctx, name, append(fetch, mime)...)
			if e != nil {
				return nil, nil, "", e
			}
			return decodeClip(offer.kind, data)
		}
		return nil, nil, "", errors.New("剪贴板没有可用的文件、PNG 图片或文字")
	}
	if err == nil {
		err = errors.New("请使用 WSL 的 powershell.exe 或 Linux 的 wl-paste、xclip，也可以直接粘贴路径")
	}
	return
}

func decodeClip(kind byte, data []byte) ([]string, []byte, string, error) {
	switch kind {
	case 'P':
		if _, err := png.DecodeConfig(bytes.NewReader(data)); err == nil {
			return nil, data, "", nil
		}
	case 'F', 'U':
		var paths []string
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSuffix(line, "\r")
			if line == "" || kind == 'U' && strings.HasPrefix(line, "#") {
				continue
			}
			path := existingFile(line)
			if path == "" || len(paths) >= 128 {
				return nil, nil, "", errors.New("请选择最多 128 个本地普通文件，检查路径是否可读")
			}
			paths = append(paths, path)
		}
		if len(paths) > 0 {
			return paths, nil, "", nil
		}
	case 'T':
		if utf8.Valid(data) && len(data) > 0 && len(data) <= 1<<20 {
			text := string(data)
			if paths := pastedPaths(text); len(paths) > 0 {
				return paths, nil, "", nil
			}
			return nil, nil, text, nil
		}
	}
	return nil, nil, "", errors.New("剪贴板内容无效或文本过长")
}

// localPath also accepts incomplete names for the @ file picker.
func localPath(s string) string {
	s = strings.TrimSpace(s)
	if n := len(s); n >= 2 && (s[0] == '\'' || s[0] == '"') && s[n-1] == s[0] {
		s = s[1 : n-1]
	}
	if strings.HasPrefix(strings.ToLower(s), "file:") {
		u, err := url.Parse(s)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Host != "" && !strings.EqualFold(u.Host, "localhost")) || !strings.HasPrefix(u.Path, "/") {
			return ""
		}
		s = u.Path
		if drivePath(s[1:]) {
			s = s[1:]
		}
	}
	if strings.ContainsAny(s, "\r\n\x00") {
		return ""
	}
	if strings.HasPrefix(s, "\\\\") || strings.HasPrefix(s, "//") {
		// Explorer can also copy files from this distribution via its UNC share.
		parts := strings.SplitN(strings.ReplaceAll(s[2:], "\\", "/"), "/", 3)
		if len(parts) != 3 || (!strings.EqualFold(parts[0], "wsl.localhost") && !strings.EqualFold(parts[0], "wsl$")) || parts[1] == "" || !strings.EqualFold(parts[1], os.Getenv("WSL_DISTRO_NAME")) {
			return ""
		}
		s = "/" + parts[2]
	}
	if drivePath(s) && runtime.GOOS != "windows" {
		return "/mnt/" + strings.ToLower(s[:1]) + "/" + strings.ReplaceAll(s[3:], "\\", "/")
	}
	if s == "~" || strings.HasPrefix(s, "~/") {
		if home, e := os.UserHomeDir(); e == nil {
			return home + s[1:]
		}
	}
	return s
}

func drivePath(s string) bool {
	return len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && (s[2] == '/' || s[2] == '\\')
}

func existingFile(raw string) string {
	path := localPath(raw)
	if path == "" {
		return ""
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return path
}

// Treat a paste as attachments only if every part names an existing regular
// file. Otherwise the caller keeps the complete original text as a message.
func pastedPaths(text string) []string {
	if len(text) > 1<<20 || !utf8.ValidString(text) {
		return nil
	}
	var paths []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if path := existingFile(line); path != "" {
			paths = append(paths, path)
		} else {
			// Parse drag-and-drop quoting without running a shell or expanding variables.
			var word strings.Builder
			var quote byte
			for i := 0; i <= len(line); i++ {
				ch := byte(' ')
				if i < len(line) {
					ch = line[i]
				}
				switch {
				case quote != 0 && ch == quote:
					quote = 0
				case quote == 0 && (ch == '\'' || ch == '"'):
					quote = ch
				case quote == 0 && (ch == ' ' || ch == '\t'):
					if word.Len() > 0 {
						path := existingFile(word.String())
						if path == "" || len(paths) >= 128 {
							return nil
						}
						paths = append(paths, path)
						word.Reset()
					}
				case ch == '\\' && quote == 0 && i+1 < len(line) && strings.ContainsRune(" \t'\"()[]{}$&;#", rune(line[i+1])):
					i++
					word.WriteByte(line[i])
				default:
					word.WriteByte(ch)
				}
			}
			if quote != 0 {
				return nil
			}
		}
		if len(paths) > 128 {
			return nil
		}
	}
	return paths
}
