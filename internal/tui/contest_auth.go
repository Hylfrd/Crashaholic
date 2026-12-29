package tui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func (a *app) contestPasteTarget() bool {
	p := &a.prefs
	return a.settings && !p.manager && p.page == 3 && p.pending == nil && p.auth.events == nil && (p.edit == nil || len(p.edit.options) == 0)
}

func (a *app) pasteContest(value string) {
	if strings.TrimSpace(value) == "" {
		return
	}
	p := &a.prefs
	if p.edit == nil {
		f := p.newEntry()
		p.edit, p.adding = &f, true
		a.draft = editor{}
	}
	if isContestDocument(value) || p.adding && strings.HasPrefix(strings.TrimSpace(value), "{") {
		p.edit.secret = true
	}
	a.note = ""
	if !a.draft.insert([]rune(strings.TrimSpace(value))) {
		a.note = "配置过长，未插入"
	}
}

func (a *app) importContest(value string) {
	id, err := a.cfg.ImportContest(strings.NewReader(value))
	if err != nil {
		a.note = err.Error()
		return
	}
	a.prefs = preferences{page: 3, profile: id}
	a.draft = editor{}
	cfg, err := settings.Load(a.cfg.Root)
	if err != nil {
		a.note = "已导入，请重新加载配置"
		return
	}
	a.cfg = cfg
	a.note = contestSaved(cfg, id, false)
}

func contestSaved(cfg settings.Config, id string, project bool) string {
	prefix := "比赛 MCP 已保存"
	if project {
		prefix = "项目 MCP 已保存"
	}
	if has, err := cfg.HasContestToken(id); err != nil {
		return prefix + "，请在设置 → 比赛 MCP 核对凭据"
	} else if has {
		return prefix + "，已配置凭据"
	}
	if project {
		return prefix + "。匿名模式；首页设置 → 比赛 MCP：Token 或 OAuth"
	}
	return prefix + "。匿名模式，可填 Token 或选 OAuth"
}

type contestAuthorizer func(context.Context, string, func(string) error, func(string)) error

type authorizationEvent struct {
	stage, link, notice    string
	finished, failedLaunch bool
	err                    error
}

// Only the active settings dialog retains the temporary browser URL.
// Closing it disconnects all pending updates, including late clipboard results.
type contestAuthorization struct {
	ctx                     context.Context
	cancel                  context.CancelFunc
	events                  chan authorizationEvent
	started                 time.Time
	id, stage, link, notice string
	failedLaunch, copying   bool
}

func (p *contestAuthorization) close() {
	if p.cancel != nil {
		p.cancel()
	}
	*p = contestAuthorization{}
}

func (a *app) startContestAuthorization(id string, authorize contestAuthorizer, open func(context.Context, string) error) {
	ctx, cancel := context.WithCancel(a.ctx)
	ch := make(chan authorizationEvent, 32)
	a.prefs.auth = contestAuthorization{ctx: ctx, cancel: cancel, events: ch, id: id, started: time.Now(), stage: "正在检查 MCP 授权要求"}
	a.note = ""
	emit := func(e authorizationEvent) {
		select {
		case ch <- e:
		case <-ctx.Done():
		}
	}
	go func() {
		err := authorize(ctx, id, func(raw string) error {
			if !validBrowserAddress(raw) {
				return errors.New("无效的授权地址")
			}
			emit(authorizationEvent{link: raw})
			if err := open(ctx, raw); err != nil && ctx.Err() == nil {
				// Keep the callback listener alive for an explicit clipboard fallback.
				emit(authorizationEvent{failedLaunch: true})
			}
			return ctx.Err()
		}, func(stage string) {
			emit(authorizationEvent{stage: stage})
		})
		emit(authorizationEvent{finished: true, err: err})
	}()
}

func (p *contestAuthorization) copyLink(copyFn func(context.Context, string) error) {
	if p.link == "" || p.copying {
		return
	}
	p.copying = true
	p.notice = "正在复制…"
	ctx, link, ch := p.ctx, p.link, p.events
	go func() {
		notice := "短时授权链接已复制，请在本机浏览器中打开"
		if err := copyFn(ctx, link); err != nil {
			notice = "复制失败，请检查系统剪贴板或 WSL 互操作"
		}
		select {
		case ch <- authorizationEvent{notice: notice}:
		case <-ctx.Done():
		}
	}()
}

func (a *app) authorizationUpdate(update authorizationEvent) {
	p := &a.prefs.auth
	switch {
	case update.finished:
		p.close()
		a.note = "OAuth 授权成功，凭据已保存"
		if update.err != nil {
			a.note = update.err.Error()
		}
	case update.stage != "":
		p.stage = update.stage
		if p.link != "" && !strings.HasPrefix(p.stage, "等待浏览器") {
			p.link, p.notice, p.failedLaunch = "", "", false
		}
	case update.link != "":
		p.link = update.link
	case update.failedLaunch:
		p.failedLaunch = true
	case update.notice != "" && p.link != "":
		p.copying, p.notice = false, update.notice
	}
}

func (a *app) drawAuthorization() {
	p := &a.prefs.auth
	a.hits = nil
	w := min(a.w-6, 72)
	x, y := (a.w-w)/2, (a.h-11)/2
	a.fill(x, y, w, 11, panel)
	a.put(x, y, w, strings.Repeat("━", w), brand, panel, false)
	a.put(x+3, y+2, w-6, "OAuth 授权  /  "+p.id, white, panel, true)
	elapsed := int(time.Since(p.started).Seconds())
	a.put(x+3, y+4, w-17, p.stage, mint, panel, true)
	a.put(x+w-14, y+4, 11, fmt.Sprintf("%02d:%02d / 4m", elapsed/60, elapsed%60), dim, panel, false)
	if p.link != "" {
		msg := "浏览器未弹出？可复制短时授权链接。"
		if p.failedLaunch {
			msg = "未能启动系统浏览器，请手动打开短时授权链接。"
		}
		if p.notice != "" {
			msg = p.notice
		}
		a.put(x+3, y+6, w-6, msg, text, panel, false)
		a.put(x+3, y+8, 19, " C 复制授权链接 ", white, active, true)
		a.hits = append(a.hits, hit{x + 3, y + 8, 16, 1, func() { p.copyLink(copyText) }})
	}
	a.put(x+w-17, y+8, 14, " Esc 取消 ", white, active, true)
	a.hits = append(a.hits, hit{x + w - 17, y + 8, 12, 1, func() { a.configKey(tcell.NewEventKey(tcell.KeyEscape, 0, 0)) }})
}

// A server-supplied authorization URL is data, never shell source. Only
// permit HTTPS and the loopback HTTP exception used by local MCP servers.
func validBrowserAddress(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.ContainsAny(raw, "\x00\r\n\t \"\\") {
		return false
	}
	local := strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback()
	return u.Scheme == "https" || u.Scheme == "http" && local
}

// Pass the entire URL over stdin. Neither the command line nor the fixed
// script contains any session-specific authorization parameters.
const launchBrowserPS = `
$ErrorActionPreference = 'Stop'
$reader = [IO.StreamReader]::new([Console]::OpenStandardInput(),[Text.Encoding]::UTF8)
$request = [Diagnostics.ProcessStartInfo]::new()
$request.FileName = $reader.ReadToEnd()
$request.UseShellExecute = $true
[void][Diagnostics.Process]::Start($request)
`

func browserCommand(ctx context.Context, raw, platform string, wsl bool) (*exec.Cmd, error) {
	if !validBrowserAddress(raw) {
		return nil, errors.New("无效的授权地址")
	}
	switch {
	case platform == "windows" || wsl:
		exe := "powershell.exe"
		if _, err := exec.LookPath(exe); err != nil && wsl {
			exe = "/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe"
		}
		cmd := exec.CommandContext(ctx, exe, "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", launchBrowserPS)
		cmd.Stdin = strings.NewReader(raw)
		return cmd, nil
	case platform == "darwin":
		return exec.CommandContext(ctx, "open", raw), nil
	default:
		return exec.CommandContext(ctx, "xdg-open", raw), nil
	}
}

func openContestBrowser(ctx context.Context, raw string) error {
	wsl := os.Getenv("WSL_INTEROP") != "" || os.Getenv("WSL_DISTRO_NAME") != ""
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	cmd, err := browserCommand(ctx, raw, runtime.GOOS, wsl)
	if err != nil {
		return err
	}
	if err = cmd.Run(); err != nil {
		return errors.New("系统浏览器启动失败，请检查桌面或 WSL 互操作")
	}
	return nil
}

func (a *app) checkContest(c settings.Config, id string) {
	a.runQuery("正在验证比赛 MCP", func(ctx context.Context) modelResponse {
		client, err := c.OpenContest(ctx, id)
		if err != nil {
			return modelResponse{err: err}
		}
		defer client.Close()
		d, err := client.Discover(ctx)
		if err != nil {
			return modelResponse{err: err}
		}
		note := fmt.Sprintf("已连接 · %d 个工具", len(d.Tools))
		return modelResponse{note: note}
	})
}
