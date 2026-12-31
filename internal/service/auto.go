package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/autonomy"
	"github.com/Hylfrd/Crashaholic/internal/autonomy/tsecbench"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

const (
	autoProviderName    = "tsecbench"
	benchmarkBaseEnv    = "BENCHMARK_BASE_URL"
	benchmarkTokenEnv   = "BENCHMARK_TOKEN"
	autoDeadlineEnv     = "CRASHAHOLIC_DEADLINE"
	autoMaxEnvironments = 3
)

func openAutonomy(ctx context.Context, db *project.Project, cfg settings.Config) (*autonomy.Runtime, error) {
	baseURL := strings.TrimSpace(os.Getenv(benchmarkBaseEnv))
	token := strings.TrimSpace(os.Getenv(benchmarkTokenEnv))
	if baseURL == "" || token == "" {
		return nil, fmt.Errorf("自动项目需要运行环境变量 %s 和 %s", benchmarkBaseEnv, benchmarkTokenEnv)
	}
	var deadline time.Time
	if raw := strings.TrimSpace(os.Getenv(autoDeadlineEnv)); raw != "" {
		var err error
		deadline, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil, fmt.Errorf("%s 必须是 RFC3339 时间: %w", autoDeadlineEnv, err)
		}
	}
	provider, err := tsecbench.New(tsecbench.Config{BaseURL: baseURL, Token: token, Deadline: deadline})
	if err != nil {
		return nil, fmt.Errorf("初始化 TSecBench 接入: %w", err)
	}
	return autonomy.Open(ctx, db.Dir, cfg, provider, autonomy.Options{
		ProviderName:    autoProviderName,
		Deadline:        deadline,
		MaxEnvironments: autoMaxEnvironments,
		MaxSolvers:      4,
	})
}

func (h *host) handleAuto(p *resident, q Request) (any, error) {
	if p.auto == nil {
		if p.err != nil {
			state := map[string]any{"phase": "unavailable", "error": p.err.Error()}
			raw, _ := json.Marshal(state)
			switch {
			case q.Action == "open":
				return Opened{ID: p.info.ID, Status: raw}, nil
			case q.Action == "snapshot" || q.Action == "command" && q.Command.Op == "status":
				return state, nil
			}
			return nil, p.err
		}
		return nil, errors.New("autonomous runtime is unavailable")
	}
	switch q.Action {
	case "open":
		cursor, err := p.auto.Cursor()
		if err != nil {
			return nil, err
		}
		status, err := p.auto.Status()
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(status)
		return Opened{ID: p.info.ID, Cursor: cursor, Status: raw}, err
	case "snapshot":
		status, err := p.auto.Status()
		if err != nil {
			return nil, err
		}
		challenges, err := p.auto.Challenges()
		if err != nil {
			return nil, err
		}
		sessions, err := p.auto.Sessions()
		if err != nil {
			return nil, err
		}
		return map[string]any{"project": p.info, "auto": status, "challenges": challenges, "sessions": sessions}, nil
	case "send":
		if len(q.Uploads) != 0 {
			return nil, errors.New("新自动模式只接收文本指令，附件接口尚未接入")
		}
		return true, p.auto.SendMessage(q.Command.Message)
	case "command":
		return handleAutoCommand(p.auto, q.Command)
	case "toggle", "pause", "resume":
		return nil, errors.New("新自动模式由 Provider 的 deadline 决定生命周期，不支持旧的本地赛程开关")
	case "options", "configure", "auto-policy", "auto-configure":
		return nil, errors.New("新自动模式不使用旧项目的赛程和人工选项")
	case "model", "mcp":
		return nil, errors.New("新自动模式尚不支持运行时替换配置")
	default:
		return nil, fmt.Errorf("新自动模式不支持操作 %q", q.Action)
	}
}

func handleAutoCommand(r *autonomy.Runtime, c Command) (any, error) {
	switch c.Op {
	case "status":
		return r.Status()
	case "events":
		return r.Events(c.After)
	case "message":
		if len(c.Files) != 0 || len(c.Images) != 0 {
			return nil, errors.New("新自动模式只接收文本指令，附件接口尚未接入")
		}
		return map[string]any{"queued": true}, r.SendMessage(c.Message)
	default:
		return nil, fmt.Errorf("新自动模式不支持旧命令 %q", c.Op)
	}
}
