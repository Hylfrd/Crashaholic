package tui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

const downloadPowerShell = `
$ErrorActionPreference = 'Stop'
$name = $env:CTFAGENT_DOWNLOAD_NAME
if ([string]::IsNullOrWhiteSpace($name)) { throw 'missing download filename' }
$name = [IO.Path]::GetFileName($name)
$dir = ''
try { $dir = (New-Object -ComObject Shell.Application).NameSpace('shell:Downloads').Self.Path } catch { }
if ([string]::IsNullOrWhiteSpace($dir)) {
    $dir = Join-Path ([Environment]::GetFolderPath('UserProfile')) 'Downloads'
}
if (!(Test-Path -LiteralPath $dir)) { [IO.Directory]::CreateDirectory($dir) | Out-Null }
$ext = [IO.Path]::GetExtension($name)
$base = [IO.Path]::GetFileNameWithoutExtension($name)
$dest = Join-Path $dir $name
$i = 1
while (Test-Path -LiteralPath $dest) {
    $dest = Join-Path $dir ("{0} ({1}){2}" -f $base, $i, $ext)
    $i++
}
$input = [Console]::OpenStandardInput()
$out = [IO.File]::Open($dest, [IO.FileMode]::CreateNew, [IO.FileAccess]::Write, [IO.FileShare]::None)
try { $input.CopyTo($out) } finally { $out.Dispose() }
[Console]::Out.Write($dest)
`

func isWSL() bool {
	return os.Getenv("WSL_DISTRO_NAME") != "" || os.Getenv("WSL_INTEROP") != ""
}

func saveArtifactDownload(ctx context.Context, artifact project.ArtifactDownload) (string, error) {
	srcPath := strings.TrimSpace(artifact.Path)
	if srcPath == "" {
		return "", errors.New("后台没有返回文件路径")
	}
	info, err := os.Lstat(srcPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 {
		return "", errors.New("待下载文件不可用")
	}
	name := cleanDownloadName(artifact.Filename)
	if runtime.GOOS == "windows" || isWSL() {
		if exe, lookErr := exec.LookPath("powershell.exe"); lookErr == nil {
			return saveViaPowerShell(ctx, exe, srcPath, name)
		}
		if runtime.GOOS == "windows" {
			return "", errors.New("未找到 powershell.exe，无法定位下载目录")
		}
	}
	dir, err := localDownloadDir(ctx)
	if err != nil {
		return "", err
	}
	return saveToDirectory(srcPath, dir, name)
}

func cleanDownloadName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.Map(func(r rune) rune {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			return '_'
		}
		if r < 32 {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimRight(name, ". ")
	if !utf8.ValidString(name) || name == "" || name == "." || name == ".." {
		name = "download.bin"
	}
	if runes := []rune(name); len(runes) > 160 {
		name = string(runes[:160])
	}
	return name
}

func saveViaPowerShell(ctx context.Context, exe, srcPath, name string) (string, error) {
	file, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer file.Close()
	cmd := exec.CommandContext(ctx, exe, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", downloadPowerShell)
	cmd.Env = append(os.Environ(), "CTFAGENT_DOWNLOAD_NAME="+name)
	cmd.Stdin = file
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		if runes := []rune(message); len(runes) > 300 {
			message = string(runes[:300]) + "…"
		}
		return "", errors.New("写入 Windows 下载目录失败：" + message)
	}
	dest := strings.TrimSpace(stdout.String())
	if dest == "" {
		return "", errors.New("Windows 未返回实际保存路径")
	}
	return dest, nil
}

func localDownloadDir(ctx context.Context) (string, error) {
	if dir := strings.TrimSpace(os.Getenv("XDG_DOWNLOAD_DIR")); dir != "" {
		return ensureDirectory(dir)
	}
	if _, err := exec.LookPath("xdg-user-dir"); err == nil {
		tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(tctx, "xdg-user-dir", "DOWNLOAD").Output()
		if err == nil {
			if dir := strings.TrimSpace(string(out)); dir != "" && dir != os.Getenv("HOME") {
				return ensureDirectory(dir)
			}
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("无法确定交互设备下载目录")
	}
	return ensureDirectory(filepath.Join(home, "Downloads"))
}

func ensureDirectory(dir string) (string, error) {
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return "", errors.New("下载目录必须是绝对路径")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return "", errors.New("下载目录不可用")
	}
	return dir, nil
}

// saveToDirectory streams a file into a non-conflicting path and never
// overwrites an existing file. It is shared by native and test paths.
func saveToDirectory(srcPath, dir, name string) (string, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer src.Close()
	name = cleanDownloadName(name)
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		candidate := name
		if i > 0 {
			candidate = base + " (" + strconvItoa(i) + ")" + ext
		}
		dest := filepath.Join(dir, candidate)
		out, openErr := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(openErr, os.ErrExist) {
			continue
		}
		if openErr != nil {
			return "", openErr
		}
		_, copyErr := io.Copy(out, src)
		closeErr := out.Close()
		if copyErr == nil {
			copyErr = closeErr
		}
		if copyErr != nil {
			_ = os.Remove(dest)
			return "", copyErr
		}
		return dest, nil
	}
	return "", errors.New("同名文件过多，无法生成不冲突的文件名")
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
