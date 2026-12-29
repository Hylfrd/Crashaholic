package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

type actionResult struct {
	note string
	err  error
}

// runAction executes only server-issued structured actions. The terminal
// never infers an action from what a message happens to look like.
func (a *app) runAction(action historyAction) {
	if action.Kind == "" {
		return
	}
	switch action.Kind {
	case project.ActionCopyFlag:
		if strings.TrimSpace(action.Copy) == "" {
			a.note = "没有可复制的 Flag 值"
			return
		}
		a.note = "正在复制 Flag…"
	case project.ActionDownloadArtifact:
		if a.backend == nil || action.TargetID == "" {
			a.note = "当前会话没有可下载的文件"
			return
		}
		a.note = "正在准备下载…"
	case project.ActionDownloadArtifactPath:
		if a.backend == nil || action.TargetID == "" || action.Copy == "" {
			a.note = "当前会话没有可下载的图片或附件"
			return
		}
		a.note = "正在准备下载…"
	default:
		a.note = "不支持的操作"
		return
	}
	done := a.action
	backend := a.backend
	copyFn := a.copyText
	if copyFn == nil {
		copyFn = copyText
	}
	saveFn := a.saveDownload
	if saveFn == nil {
		saveFn = saveArtifactDownload
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		var result actionResult
		switch action.Kind {
		case project.ActionCopyFlag:
			if err := copyFn(ctx, action.Copy); err != nil {
				result.err = fmt.Errorf("复制失败：%w", err)
			} else {
				result.note = "已复制 Flag"
			}
		case project.ActionDownloadArtifact:
			if backend == nil {
				result.err = errors.New("后台未连接")
				break
			}
			artifact, err := backend.exportArtifact(action.TargetID)
			if err != nil {
				result.err = fmt.Errorf("文件不可下载：%w", err)
				break
			}
			dest, err := saveFn(ctx, artifact)
			if err != nil {
				result.err = fmt.Errorf("保存失败：%w", err)
				break
			}
			result.note = "已保存到 " + filepathForNote(dest)
		case project.ActionDownloadArtifactPath:
			if backend == nil {
				result.err = errors.New("后台未连接")
				break
			}
			artifact, err := backend.exportArtifactPath(action.TargetID, action.Copy)
			if err != nil {
				result.err = fmt.Errorf("文件不可下载：%w", err)
				break
			}
			dest, err := saveFn(ctx, artifact)
			if err != nil {
				result.err = fmt.Errorf("保存失败：%w", err)
				break
			}
			result.note = "已保存到 " + filepathForNote(dest)
		}
		if done == nil {
			return
		}
		select {
		case done <- result:
		default:
		}
	}()
}

func filepathForNote(path string) string {
	path = strings.TrimSpace(path)
	const max = 120
	if runes := []rune(path); len(runes) > max {
		return "…" + string(runes[len(runes)-max:])
	}
	return path
}
