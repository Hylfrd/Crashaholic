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
	autoProviderName  = "tsecbench"
	benchmarkBaseEnv  = "BENCHMARK_BASE_URL"
	benchmarkTokenEnv = "BENCHMARK_TOKEN"
	autoDeadlineEnv   = "CRASHAHOLIC_DEADLINE"
)

type benchmarkRuntimeConfig struct {
	BaseURL               string
	Token                 string
	Deadline              time.Time
	MaxEnvironments       int
	MaxSolvers            int
	PollInterval          time.Duration
	DefaultCompletionRule string
	DefaultHintLimit      int
}

type autoSnapshot struct {
	Project    project.Info                 `json:"project"`
	Auto       autonomy.Status              `json:"auto"`
	Challenges []autonomy.ChallengeProgress `json:"challenges"`
	Sessions   []autonomy.SessionRecord     `json:"sessions"`
}

func resolveBenchmarkRuntimeConfig(cfg settings.Config) (benchmarkRuntimeConfig, error) {
	b := cfg.Benchmark
	b.Normalize()
	if b.Provider == "" {
		b = settings.DefaultBenchmarkConfig()
	}
	if b.MaxEnvironments == 0 {
		b.MaxEnvironments = 3
	}
	if b.MaxSolvers == 0 {
		b.MaxSolvers = 4
	}
	if b.PollSeconds == 0 {
		b.PollSeconds = 20
	}
	if err := b.Validate(); err != nil {
		return benchmarkRuntimeConfig{}, err
	}
	baseURL := b.BaseURL
	envBase := strings.TrimRight(strings.TrimSpace(os.Getenv(benchmarkBaseEnv)), "/")
	envToken := strings.TrimSpace(os.Getenv(benchmarkTokenEnv))
	token := ""
	if baseURL != "" {
		var err error
		token, err = settings.ReadBenchmarkToken(cfg.Root, baseURL)
		if err != nil {
			return benchmarkRuntimeConfig{}, fmt.Errorf("读取评测 Token: %w", err)
		}
		if token == "" && (envBase == "" || envBase == baseURL) {
			token = envToken
		}
	} else {
		baseURL, token = envBase, envToken
	}
	if baseURL == "" || token == "" {
		return benchmarkRuntimeConfig{}, errors.New("请在设置→自动评测中填写服务地址和 Token，或提供 BENCHMARK_BASE_URL 与 BENCHMARK_TOKEN")
	}
	var deadline time.Time
	rawDeadline := b.Deadline
	if rawDeadline == "" {
		rawDeadline = strings.TrimSpace(os.Getenv(autoDeadlineEnv))
	}
	if rawDeadline != "" {
		var err error
		deadline, err = time.Parse(time.RFC3339, rawDeadline)
		if err != nil {
			return benchmarkRuntimeConfig{}, fmt.Errorf("评测截止时间必须是 RFC3339 时间: %w", err)
		}
	}
	return benchmarkRuntimeConfig{
		BaseURL: baseURL, Token: token, Deadline: deadline,
		MaxEnvironments: b.MaxEnvironments, MaxSolvers: b.MaxSolvers,
		PollInterval:          time.Duration(b.PollSeconds) * time.Second,
		DefaultCompletionRule: b.DefaultCompletionRule,
		DefaultHintLimit:      b.DefaultHintLimit,
	}, nil
}

func openAutonomy(ctx context.Context, db *project.Project, cfg settings.Config) (*autonomy.Runtime, error) {
	runtimeConfig, err := resolveBenchmarkRuntimeConfig(cfg)
	if err != nil {
		return nil, err
	}
	provider, err := tsecbench.New(tsecbench.Config{
		BaseURL: runtimeConfig.BaseURL, Token: runtimeConfig.Token, Deadline: runtimeConfig.Deadline,
	})
	if err != nil {
		return nil, fmt.Errorf("初始化 TSecBench 接入: %w", err)
	}
	return autonomy.Open(ctx, db.Dir, cfg, provider, autonomy.Options{
		ProviderName:          autoProviderName,
		Deadline:              runtimeConfig.Deadline,
		MaxEnvironments:       runtimeConfig.MaxEnvironments,
		MaxSolvers:            runtimeConfig.MaxSolvers,
		PollInterval:          runtimeConfig.PollInterval,
		DefaultCompletionRule: runtimeConfig.DefaultCompletionRule,
		DefaultHintLimit:      runtimeConfig.DefaultHintLimit,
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
			case q.Action == "snapshot":
				return autoSnapshot{
					Project: p.info,
					Auto: autonomy.Status{Provider: autoProviderName, Phase: "unavailable",
						LastError: p.err.Error()},
					Challenges: []autonomy.ChallengeProgress{},
					Sessions: []autonomy.SessionRecord{{
						ID: p.info.MainID, Role: "main", Status: "idle",
					}},
				}, nil
			case q.Action == "command" && q.Command.Op == "status":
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
		sessions, err := p.auto.ViewSessions()
		if err != nil {
			return nil, err
		}
		return autoSnapshot{Project: p.info, Auto: status, Challenges: challenges, Sessions: sessions}, nil
	case "send":
		if len(q.Uploads) != 0 {
			return nil, errors.New("新自动模式只接收文本指令，附件接口尚未接入")
		}
		sessions, err := p.auto.ViewSessions()
		if err != nil {
			return nil, err
		}
		sessionID := q.Command.Session
		mainID := ""
		if len(sessions) > 0 {
			mainID = sessions[0].ID
		}
		if sessionID != "" && sessionID != "main" && sessionID != mainID {
			return nil, errors.New("新自动模式目前只支持向 AutoMain 发送指令；Solver 由 Main 管理")
		}
		return true, p.auto.SendMainMessage(q.Command.Message)
	case "history":
		return autoHistory(p.auto, q.Command.Session)
	case "preview":
		return autoPreview(p.auto, q.Command.Session)
	case "auto-settings":
		return p.auto.Settings()
	case "auto-configure-settings":
		return p.auto.Configure(q.AutoSettings)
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
	case "history":
		return autoHistory(r, c.Session)
	case "preview":
		return autoPreview(r, c.Session)
	case "message":
		if len(c.Files) != 0 || len(c.Images) != 0 {
			return nil, errors.New("新自动模式只接收文本指令，附件接口尚未接入")
		}
		return map[string]any{"queued": true}, r.SendMainMessage(c.Message)
	default:
		return nil, fmt.Errorf("新自动模式不支持旧命令 %q", c.Op)
	}
}

func autoSessionID(r *autonomy.Runtime, requested string) (string, error) {
	sessions, err := r.ViewSessions()
	if err != nil {
		return "", err
	}
	if len(sessions) == 0 {
		return "", errors.New("自动运行没有会话")
	}
	if requested == "" || requested == "main" {
		return sessions[0].ID, nil
	}
	for _, session := range sessions {
		if session.ID == requested {
			return requested, nil
		}
	}
	return "", fmt.Errorf("未找到自动会话 %s", requested)
}

func autoPreview(r *autonomy.Runtime, requested string) (HistoryEntry, error) {
	id, err := autoSessionID(r, requested)
	if err != nil {
		return HistoryEntry{}, err
	}
	preview, err := r.Preview(id)
	if err != nil || preview.ID == 0 {
		return HistoryEntry{}, err
	}
	return HistoryEntry{
		ID: preview.ID, Position: 3, Label: "输出中", SessionID: id,
		Text: preview.Text, Detail: preview.Tool, StartedMS: preview.StartedMS,
		ActivityVersion: int64(preview.Activities),
	}, nil
}

func autoHistory(r *autonomy.Runtime, requested string) ([]HistoryEntry, error) {
	id, err := autoSessionID(r, requested)
	if err != nil {
		return nil, err
	}
	role := "Main"
	sessions, _ := r.ViewSessions()
	for _, session := range sessions {
		if session.ID == id {
			role = displayAutoRole(session.Role)
			break
		}
	}
	turns, err := r.History(id)
	if err != nil {
		return nil, err
	}
	out := make([]HistoryEntry, 0, len(turns)*3)
	for _, turn := range turns {
		label := "系统"
		if turn.Source == "user" {
			label = "你"
		} else if turn.Role == "solver" {
			label = "会话委派"
		}
		detail := turn.Status
		if detail == "completed" || detail == "failed" {
			detail = "delivered"
		}
		out = append(out, HistoryEntry{
			ID: turn.ID, Position: 0, Label: label, Text: turn.Message,
			Detail: detail, SessionID: id, StartedMS: turn.StartedMS,
		})
		for _, activity := range turn.Activities {
			out = append(out, HistoryEntry{
				ID: turn.ID, Position: 4, ActivityID: activity.ID,
				ActivityVersion: activity.UpdatedMS, SessionID: id,
				Label: "工具", Text: activity.Name, Detail: activity.Status,
				Instruction: activity.Instruction, Result: activity.Result,
				StartedMS: activity.CreatedMS, EndedMS: activity.UpdatedMS,
			})
		}
		if turn.Status == "running" {
			out = append(out, HistoryEntry{
				ID: turn.ID, Position: 3, Label: "输出中", SessionID: id,
				Text: turn.Preview, Detail: turn.ToolName, StartedMS: turn.StartedMS,
				ActivityVersion: int64(len(turn.Activities)),
			})
		}
		switch {
		case turn.Status == "failed" && turn.Error != "":
			out = append(out, HistoryEntry{
				ID: turn.ID, Position: 1, Label: "系统", Text: turn.Error,
				SessionID: id, EndedMS: turn.FinishedMS,
			})
		case turn.Status == "completed":
			out = append(out, HistoryEntry{
				ID: turn.ID, Position: 1, Label: role, Text: turn.Result,
				SessionID: id, EndedMS: turn.FinishedMS,
			})
		}
	}
	return out, nil
}

func displayAutoRole(role string) string {
	switch role {
	case "main":
		return "Main"
	case "solver":
		return "Solver"
	default:
		if role == "" {
			return "系统"
		}
		return strings.ToUpper(role[:1]) + role[1:]
	}
}
