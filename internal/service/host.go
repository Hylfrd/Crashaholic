// Package service owns the project locks, databases and runtimes. Clients
// address projects by ID; a connection never owns a project's lifetime.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"

	autop "github.com/Hylfrd/Crashaholic/internal/auto"
	"github.com/Hylfrd/Crashaholic/internal/manual"
	"github.com/Hylfrd/Crashaholic/internal/project"
	rt "github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

type Request struct {
	Action, Project, Mode, Profile string
	ArtifactID                     string
	ArtifactPath                   string
	Command                        Command
	Uploads                        []project.Upload
	Before, Next                   rt.Options
	TurnID, StartedMS              int64
	AutoMaxChallenges              int    `json:"auto_max_challenges,omitempty"`
	FirstRoundSeconds              *int64 `json:"first_round_seconds,omitempty"`
	OmitAutoStatus                 bool   `json:"omit_auto_status,omitempty"`
}
type ProjectState struct {
	project.Info
	Running int           `json:"running_turns"`
	Queued  int           `json:"queued_messages"`
	Options rt.Options    `json:"options"`
	Auto    *autop.Status `json:"auto,omitempty"`
	Error   string        `json:"error,omitempty"`
}
type Status struct {
	PID      int            `json:"pid"`
	Projects []ProjectState `json:"projects"`
}
type Opened struct {
	ID     string
	Cursor int64
	Status json.RawMessage
}

type resident struct {
	mu        sync.Mutex
	transfers int
	info      project.Info
	app       projectRuntime
	err       error
}
type host struct {
	ctx      context.Context
	root     string
	mu       sync.RWMutex
	projects map[string]*resident
}

type environmentPolicyRuntime interface {
	EnvironmentPolicySnapshot() (rt.EnvironmentPolicySnapshot, error)
	EnvironmentPolicySettings() (int64, int64, int64, error)
	ConfigureEnvironmentPolicySettings(int64, int64, int64) error
}

func newHost(ctx context.Context, root string) (*host, error) {
	list, err := project.List(root)
	if err != nil {
		return nil, err
	}
	cfg, err := settings.Load(root)
	if err != nil {
		return nil, err
	}
	h := &host{ctx: ctx, root: root, projects: map[string]*resident{}}
	for _, info := range list {
		if _, exists := h.projects[info.ID]; exists {
			h.close()
			return nil, errors.New("项目 ID 重复，无法启动后台")
		}
		item := &resident{info: info}
		h.projects[info.ID] = item
		p, e := project.OpenListed(root, info)
		if e != nil {
			item.err = e
			continue
		}
		item.start(ctx, p, cfg)
	}
	return h, nil
}

func (p *resident) start(ctx context.Context, db *project.Project, cfg settings.Config) {
	switch p.info.Mode {
	case "manual":
		p.app, p.err = manual.OpenPaused(ctx, db, cfg, nil)
	case "auto":
		p.app, p.err = autop.OpenPaused(ctx, db, cfg, nil)
	default:
		p.err = fmt.Errorf("unknown project mode %q", p.info.Mode)
	}
	if p.err != nil {
		_ = db.Close()
		p.app = nil
	}
}
func (p *resident) close() {
	if p.app != nil {
		db := p.app.Project()
		p.app.Close()
		if db != nil {
			_ = db.Close()
		}
		p.app = nil
	}
}

// Apply settings to a paused, idle project on an explicit operation, never
// by entering a view. In-flight turns retain the configuration they own.
func (h *host) refreshIdle(p *resident) error {
	app := p.app
	o, err := app.Options()
	if err != nil || !o.Paused {
		return err
	}
	cfg, err := settings.Load(h.root)
	if err != nil {
		return err
	}
	if reflect.DeepEqual(cfg, app.RuntimeConfig()) {
		return nil
	}
	if app.Busy() || p.transfers != 0 {
		return nil
	}
	held := app.Held()
	db := app.Project()
	app.Close()
	p.app = nil
	p.start(h.ctx, db, cfg)
	if p.err == nil && held {
		return p.app.PauseFromUI(true)
	}
	return p.err
}
func (h *host) close() {
	for _, p := range h.projects {
		p.close()
	}
}

func (p *resident) status() ProjectState {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := ProjectState{Info: p.info}
	if p.err != nil {
		state.Error = p.err.Error()
		return state
	}
	o, err := p.app.Options()
	if err != nil {
		state.Error = err.Error()
		return state
	}
	state.Options = o
	if runtime, ok := p.app.(automaticRuntime); ok {
		status := runtime.AutoStatus()
		state.Auto = &status
	}
	state.Running, state.Queued, err = p.app.Project().TurnCounts()
	if err != nil {
		state.Error = err.Error()
	}
	return state
}

func (h *host) create(name, mode string) (project.Info, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cfg, err := settings.Load(h.root)
	if err != nil {
		return project.Info{}, err
	}
	db, err := project.Create(h.root, name, mode)
	if err != nil {
		return project.Info{}, err
	}
	p := &resident{info: db.Info}
	h.projects[p.info.ID] = p
	p.start(h.ctx, db, cfg)
	return p.info, p.err
}

func (h *host) remove(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.projects[id]
	if p == nil {
		return errors.New("项目已变更，请刷新")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	if p.transfers != 0 {
		return errors.New("项目仍在传输文件，请待本次传输结束再删除")
	}
	// A confirmed deletion drains workers before releasing the project lock.
	p.close()
	if err := project.Delete(h.root, p.info); err != nil {
		p.err = err
		return err
	}
	delete(h.projects, id)
	return nil
}

func (h *host) handle(q Request) (any, error) {
	switch q.Action {
	case "ping":
		return os.Getpid(), nil
	case "list", "status":
		h.mu.RLock()
		defer h.mu.RUnlock()
		// Resident metadata is immutable; listing it needs no runtime or DB access.
		list := make([]project.Info, 0, len(h.projects))
		for _, p := range h.projects {
			list = append(list, p.info)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Dir < list[j].Dir })
		if q.Action == "list" {
			return list, nil
		}
		rows := make([]ProjectState, len(list))
		for i, info := range list {
			rows[i] = h.projects[info.ID].status()
		}
		return Status{PID: os.Getpid(), Projects: rows}, nil
	case "create":
		return h.create(q.Project, q.Mode)
	case "delete_confirmed":
		return true, h.remove(q.Project)
	}
	h.mu.RLock()
	p := h.projects[q.Project]
	if p == nil && q.Action == "open" {
		for _, v := range h.projects {
			if v.info.Name == q.Project {
				p = v
				break
			}
		}
	}
	if p == nil {
		h.mu.RUnlock()
		return nil, errors.New("后台未找到该项目，请返回首页刷新")
	}
	p.mu.Lock()
	h.mu.RUnlock()
	defer p.mu.Unlock()
	if p.err != nil {
		return nil, p.err
	}
	autoKick := q.Action == "toggle" || q.Action == "resume" || q.Action == "pause" ||
		q.Action == "configure" ||
		q.Action == "command" && (q.Command.Op == "resume" || q.Command.Op == "message" || q.Command.Op == "configure")
	if autoKick {
		if runtime, ok := p.app.(automaticRuntime); ok {
			defer runtime.WakeAuto()
		}
	}
	switch q.Action {
	case "toggle", "resume", "send", "configure", "model", "mcp":
		if err := h.refreshIdle(p); err != nil {
			return nil, err
		}
	case "command":
		if q.Command.Op == "resume" || q.Command.Op == "message" || q.Command.Op == "configure" {
			if err := h.refreshIdle(p); err != nil {
				return nil, err
			}
		}
	}
	r := p.app
	// A long upload pins this resident, but does not monopolize control.
	// The last enqueue is serialized against pause inside Runtime.
	if hasStreamingUpload(q) {
		p.transfers++
		p.mu.Unlock()
		defer func() { p.mu.Lock(); p.transfers-- }()
	}
	switch q.Action {
	case "open":
		x := Opened{ID: p.info.ID}
		var err error
		if x.Cursor, err = r.Project().EventCursor(); err != nil {
			return nil, err
		}
		state, err := r.Status()
		if err != nil {
			return nil, err
		}
		x.Status, err = json.Marshal(state)
		return x, err
	case "command":
		return handle(h.ctx, r, q.Command)
	case "snapshot":
		state, err := r.Status()
		if err != nil {
			return nil, err
		}
		usage, err := r.TokenUsage()
		if err != nil {
			return nil, err
		}
		state["usage"] = usage
		state["summary"], err = r.ProjectSummary(usage)
		if runtime, ok := p.app.(automaticRuntime); ok && !q.OmitAutoStatus {
			state["auto"] = runtime.AutoStatus()
		}
		return state, err
	case "history":
		return history(r, q.Command.Session)
	case "artifact-export":
		if strings.TrimSpace(q.ArtifactPath) != "" {
			return r.Project().ResolveArtifactPath(q.Command.Session, q.ArtifactPath)
		}
		return r.Project().ResolveArtifactDownload(q.ArtifactID)
	case "preview":
		return preview(r, q.Command.Session), nil
	case "send":
		return r.SendFiles(q.Command.Session, q.Command.Message, q.Uploads)
	case "options":
		return r.Options()
	case "auto-policy":
		runtime, ok := p.app.(automaticRuntime)
		if !ok {
			return nil, errors.New("仅自动项目提供自动接题设置")
		}
		return runtime.AutoPolicy()
	case "environment-policy":
		environmentRuntime, ok := p.app.(environmentPolicyRuntime)
		if !ok {
			return nil, errors.New("当前项目不支持容器时间策略")
		}
		return environmentRuntime.EnvironmentPolicySnapshot()
	case "auto-configure":
		runtime, ok := p.app.(automaticRuntime)
		if !ok {
			return nil, errors.New("仅自动项目提供自动接题设置")
		}
		return true, func() error {
			if q.FirstRoundSeconds != nil && *q.FirstRoundSeconds < 0 {
				return errors.New("第一轮单容器时长不能为负数")
			}
			if q.AutoMaxChallenges != 0 {
				if _, err := runtime.SetAutoMaxActive(q.AutoMaxChallenges); err != nil {
					return err
				}
			} else if q.FirstRoundSeconds == nil {
				return errors.New("自动接题上限必须提供")
			}
			if q.FirstRoundSeconds != nil {
				environmentRuntime, ok := p.app.(environmentPolicyRuntime)
				if !ok {
					return errors.New("当前项目不支持容器时间策略")
				}
				maxEnv, leaseMS, _, err := environmentRuntime.EnvironmentPolicySettings()
				if err != nil {
					return err
				}
				if err = environmentRuntime.ConfigureEnvironmentPolicySettings(maxEnv, leaseMS, *q.FirstRoundSeconds*1000); err != nil {
					return err
				}
			}
			return nil
		}()
	case "configure":
		return true, r.SaveOptions(q.Before, q.Next)
	case "stop_turn":
		return true, r.StopTurn(q.Command.Session, q.TurnID, q.StartedMS)
	case "toggle":
		return true, r.TogglePause()
	case "pause":
		return true, r.PauseFromUI(true)
	case "resume":
		return true, r.PauseFromUI(false)
	case "model":
		return true, r.SetSessionModel(q.Command.Session, q.Profile)
	case "mcp":
		_, err := r.ImportContestJSON(strings.TrimSpace(q.Command.Message))
		return true, err
	default:
		return nil, fmt.Errorf("未知后台操作 %q", q.Action)
	}
}
