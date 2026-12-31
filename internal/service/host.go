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

	"github.com/Hylfrd/Crashaholic/internal/autonomy"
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
	AutoSettings                   autonomy.RuntimeSettings
	TurnID, StartedMS              int64
	AutoMaxChallenges              int `json:"auto_max_challenges,omitempty"`
}
type ProjectState struct {
	project.Info
	Running int              `json:"running_turns"`
	Queued  int              `json:"queued_messages"`
	Options rt.Options       `json:"options"`
	Auto    *autonomy.Status `json:"auto,omitempty"`
	Error   string           `json:"error,omitempty"`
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
	base      *project.Project
	r         *rt.Runtime
	auto      *autonomy.Runtime
	err       error
}
type host struct {
	ctx      context.Context
	root     string
	mu       sync.RWMutex
	projects map[string]*resident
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
	if p.info.Mode == "auto" {
		p.base = db
		p.auto, p.err = openAutonomy(ctx, db, cfg)
		if p.err != nil {
			return
		}
		status, statusErr := p.auto.Status()
		if statusErr != nil {
			p.err = statusErr
			return
		}
		if status.Phase == "prepared" || status.Phase == "running" {
			p.err = p.auto.Start()
		}
		return
	}
	p.r, p.err = rt.OpenPaused(ctx, db, cfg, nil)
	if p.err != nil {
		_ = db.Close()
	}
}
func (p *resident) close() {
	if p.r != nil {
		p.r.Close()
		_ = p.r.P.Close()
		p.r = nil
	}
	if p.auto != nil {
		_ = p.auto.Close()
		p.auto = nil
	}
	if p.base != nil {
		_ = p.base.Close()
		p.base = nil
	}
}

// Apply settings to a paused, idle project on an explicit operation, never
// by entering a view. In-flight turns retain the configuration they own.
func (h *host) refreshIdle(p *resident) error {
	if p.info.Mode == "auto" {
		return nil
	}
	o, err := p.r.Options()
	if err != nil || !o.Paused {
		return err
	}
	cfg, err := settings.Load(h.root)
	if err != nil {
		return err
	}
	if reflect.DeepEqual(cfg, p.r.Config) {
		return nil
	}
	if p.r.Busy() || p.transfers != 0 {
		return nil
	}
	held := p.r.Held()
	db := p.r.P
	p.r.Close()
	p.start(h.ctx, db, cfg)
	if p.err == nil && held {
		return p.r.PauseFromUI(true)
	}
	return p.err
}
func (h *host) close() {
	for _, p := range h.projects {
		p.close()
	}
}

func (h *host) list() ([]ProjectState, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]ProjectState, 0, len(h.projects))
	for _, p := range h.projects {
		p.mu.Lock()
		state := ProjectState{Info: p.info}
		if p.err != nil {
			state.Error = p.err.Error()
		} else if p.info.Mode == "auto" {
			if p.auto == nil {
				state.Error = "automatic runtime is unavailable"
			} else {
				status, err := p.auto.Status()
				if err != nil {
					state.Error = err.Error()
				} else {
					state.Auto = &status
					state.Running = status.RunningWorkers
				}
			}
		} else {
			o, err := p.r.Options()
			if err != nil {
				state.Error = err.Error()
			} else {
				state.Options = o
				state.Running, state.Queued, err = p.r.P.TurnCounts()
				if err != nil {
					state.Error = err.Error()
				}
			}
		}
		p.mu.Unlock()
		out = append(out, state)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dir < out[j].Dir })
	return out, nil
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
	if mode == "auto" && p.err != nil {
		// Keep the project visible and inspectable. Its provider error is
		// reported through status instead of making a created project look
		// as though creation itself failed.
		return p.info, nil
	}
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
	if p.err != nil && p.r == nil && p.auto == nil && p.base == nil {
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
	case "status":
		rows, err := h.list()
		return Status{PID: os.Getpid(), Projects: rows}, err
	case "list":
		rows, err := h.list()
		list := make([]project.Info, len(rows))
		for i := range rows {
			list[i] = rows[i].Info
		}
		return list, err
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
	if p.info.Mode == "auto" && p.r == nil {
		return h.handleAuto(p, q)
	}
	if p.err != nil {
		return nil, p.err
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
	r := p.r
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
		if x.Cursor, err = r.P.EventCursor(); err != nil {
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
		return state, err
	case "history":
		return history(r, q.Command.Session)
	case "artifact-export":
		if strings.TrimSpace(q.ArtifactPath) != "" {
			return r.P.ResolveArtifactPath(q.Command.Session, q.ArtifactPath)
		}
		return r.P.ResolveArtifactDownload(q.ArtifactID)
	case "preview":
		return preview(r, q.Command.Session), nil
	case "send":
		return r.SendFiles(q.Command.Session, q.Command.Message, q.Uploads)
	case "options":
		return r.Options()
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
