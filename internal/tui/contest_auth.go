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

	"github.com/Autumn-27/artex/internal/settings"
)

func (a *app) contestPasteTarget() bool {
	p := &a.prefs
	return a.settings && !p.manager && p.page == 3 && p.pending == nil && (p.edit == nil || len(p.edit.options) == 0)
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

type contestAuthorizer func(context.Context, string, func(string) error) error

func (a *app) startContestAuthorization(id string, authorize contestAuthorizer) {
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Minute)
	ch := make(chan modelResponse, 1)
	a.prefs.pending, a.prefs.cancel = ch, cancel
	a.note = "正在请求 OAuth，请在系统浏览器中授权 · Esc 取消"
	go func() {
		defer cancel()
		err := authorize(ctx, id, func(raw string) error {
			return openContestBrowser(ctx, raw)
		})
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && err != nil {
			err = errors.New("OAuth 等待超时，请重新授权")
		}
		ch <- modelResponse{note: "OAuth 授权成功，凭据已保存", err: err}
	}()
}

// A server-supplied authorization URL is data, never shell source. Only
// permit HTTPS and the loopback HTTP exception used by local MCP servers.
func browserCommand(ctx context.Context, raw, platform string, wsl bool) (*exec.Cmd, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.ContainsAny(raw, "\x00\r\n\t \"\\") {
		return nil, errors.New("无效的授权地址")
	}
	local := strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return nil, errors.New("授权地址必须使用 HTTPS 或回环地址")
	}
	switch {
	case platform == "windows" || wsl:
		return exec.CommandContext(ctx, "rundll32.exe", "url.dll,FileProtocolHandler", raw), nil
	case platform == "darwin":
		return exec.CommandContext(ctx, "open", raw), nil
	default:
		return exec.CommandContext(ctx, "xdg-open", raw), nil
	}
}

func openContestBrowser(ctx context.Context, raw string) error {
	wsl := os.Getenv("WSL_INTEROP") != "" || os.Getenv("WSL_DISTRO_NAME") != ""
	cmd, err := browserCommand(ctx, raw, runtime.GOOS, wsl)
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return errors.New("系统浏览器启动失败，请检查桌面或 WSL 互操作")
	}
	go func() { _ = cmd.Wait() }()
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
		return modelResponse{note: fmt.Sprintf("已连接 · %d 个工具", len(d.Tools))}
	})
}
