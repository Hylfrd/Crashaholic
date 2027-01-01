package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func (a *app) contestPasteTarget() bool {
	p := &a.prefs
	return a.settings && p.page == 3 && p.pending == nil && (p.edit == nil || len(p.edit.options) == 0)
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
	envName := cfg.ContestTokenEnv(id)
	if resolution, err := settings.ResolveSecret(cfg.Root, envName); err == nil && resolution.Value != "" {
		source := "环境变量"
		if resolution.Source == "config" {
			source = "本地加密配置"
		}
		return prefix + "，Token 来自" + source + " " + envName
	}
	if project {
		return prefix + "。未检测到环境变量或本地加密凭据 " + envName
	}
	return prefix + "。未检测到环境变量或本地加密凭据 " + envName + "，可稍后注入"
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
