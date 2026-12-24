package runtime

import (
	"context"
	"errors"
	"time"
	_ "time/tzdata"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/settings"
)

type Options struct {
	WebSearch bool   `json:"web_search"`
	Zone      string `json:"timezone"`
	Server    string `json:"server"`
	Start     int64  `json:"start_ms"`
	End       int64  `json:"end_ms"`
	Writeups  bool   `json:"writeups"`
	Paused    bool   `json:"paused"`
}

func (r *Runtime) Options() (Options, error) {
	var o Options
	err := r.P.DB.QueryRow("SELECT server,start_ms,end_ms,writeups,paused,zone,web_search FROM options").Scan(&o.Server, &o.Start, &o.End, &o.Writeups, &o.Paused, &o.Zone, &o.WebSearch)
	return o, err
}
func (r *Runtime) Configure(server, start, end string, wp *bool) error {
	o, e := r.Options()
	if e != nil {
		return e
	}
	before := o
	if server != "" {
		o.Server = server
	}
	if wp != nil {
		o.Writeups = *wp
	}
	if start != "" || end != "" {
		a, e := time.Parse(time.RFC3339, start)
		if e != nil {
			return e
		}
		b, e := time.Parse(time.RFC3339, end)
		if e != nil {
			return e
		}
		if !b.After(a) {
			return errors.New("end must be after start")
		}
		o.Start, o.End = a.UnixMilli(), b.UnixMilli()
	}
	return r.SaveOptions(before, o)
}

// SaveOptions never silently resumes a paused project, or overwrites a
// concurrent schedule change from another client while the user is editing.
func (r *Runtime) SaveOptions(before, after Options) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	current, err := r.Options()
	if err != nil {
		return err
	}
	if current != before {
		return errors.New("项目设置已变更，请重新打开设置")
	}
	if after.Zone == "" {
		after.Zone = "Asia/Shanghai"
	}
	if _, err = time.LoadLocation(after.Zone); err != nil {
		return errors.New("时区无效")
	}
	if r.P.Info.Mode == "manual" && (after.Start != before.Start || after.End != before.End) && !after.Unscheduled() {
		return errors.New("手动项目由用户启停，不设赛程")
	}
	if (after.Start != 0 || after.End != 0) && (after.Start <= 0 || after.End <= after.Start) {
		return errors.New("请填写完整赛程，结束时间须晚于开始时间")
	}
	// A user may register a new service while this manual project is open.
	// Refresh only the MCP catalog on explicit binding, not the run switch.
	servers := r.Config.Servers
	if r.managed && after.Server != "" && before.Server != after.Server {
		if len(r.active) > 0 {
			return errors.New("请在当前会话结束后切换比赛 MCP")
		}
		latest, e := settings.Load(r.Config.Root)
		if e != nil {
			return e
		}
		if _, ok := latest.Servers[after.Server]; ok {
			servers = latest.Servers
		}
	}
	if after.Server != "" {
		if _, ok := servers[after.Server]; !ok {
			return errors.New("请选择有效的 MCP 服务")
		}
	}
	if r.P.Info.Mode == "auto" && after.Server != before.Server && before.Server != "" {
		cs, err := r.P.Challenges()
		if err != nil {
			return err
		}
		for _, c := range cs {
			if c.ExternalID != "" && c.Source == before.Server {
				return errors.New("已有平台赛题，不能更换比赛来源")
			}
		}
	}
	if r.P.Info.Mode == "manual" && before.Server != after.Server {
		var bound bool
		if err := r.P.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id!='')", before.Server).Scan(&bound); err != nil {
			return err
		}
		if bound {
			return errors.New("已有平台题号关联，不能切换提交服务")
		}
	}
	after.Paused = current.Paused
	// Changing a schedule or its source requires the user to arm it again.
	if r.P.Info.Mode == "auto" && (after.Start != before.Start || after.End != before.End || after.Server != before.Server) {
		after.Paused = true
	}
	_, err = r.P.DB.Exec("UPDATE options SET server=?,start_ms=?,end_ms=?,writeups=?,zone=?,paused=?,web_search=? WHERE id=1", after.Server, after.Start, after.End, after.Writeups, after.Zone, after.Paused, after.WebSearch)
	if err != nil {
		return err
	}
	if r.managed && after.Server != "" && before.Server != after.Server {
		r.Config.Servers = servers
	}
	if after.Paused && !before.Paused {
		r.hold = true
	}
	r.paused = after.Paused
	r.syncSchedule(after)
	r.signal()
	return nil
}

func (o Options) InWindow(mode string) bool {
	if o.Paused {
		return false
	}
	if mode == "manual" {
		return true
	}
	now := time.Now().UnixMilli()
	return o.Server != "" && o.Start > 0 && now >= o.Start && now < o.End
}

func (o Options) Unscheduled() bool { return o.Start == 0 && o.End == 0 }

// Caller holds mu. Preserve interrupted work so rescheduling remains reversible.
func (r *Runtime) syncSchedule(o Options) {
	ready := o.InWindow(r.P.Info.Mode)
	if ready != r.windowOpen {
		r.windowOpen = ready
		if ready {
			r.windowCtx, r.endWindow = context.WithCancel(r.ctx)
		} else {
			r.endWindow()
			r.stopJobs("", "")
		}
		r.signal()
	}
	for _, v := range r.active {
		if r.hold || (!ready && v.session.Role != "main") || (v.session.Role == "writeup" && !o.Writeups) {
			v.cancel(agent.AbortPausedByUser)
		}
	}
}
func (r *Runtime) Schedule(start, end string) error { return r.Configure("", start, end, nil) }

func (o Options) connectedWindow(mode string) bool {
	return o.Server != "" && o.InWindow(mode)
}
func (r *Runtime) live(server string) bool {
	o, e := r.Options()
	return e == nil && o.Server == server && o.connectedWindow(r.P.Info.Mode)
}

func (r *Runtime) Pause(pause bool) error {
	return r.setPaused(pause, false, false)
}

// PauseFromUI receives the explicit start/stop key in the local terminal.
func (r *Runtime) PauseFromUI(pause bool) error {
	return r.setPaused(pause, true, false)
}

// TogglePause serializes key presses with dispatch, regardless of client snapshots.
func (r *Runtime) TogglePause() error { return r.setPaused(false, true, true) }
func (r *Runtime) setPaused(pause, user, toggle bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.Options()
	if err != nil {
		return err
	}
	if toggle {
		pause = !o.Paused
	}
	if o.Paused == pause && (!pause || r.hold) {
		return nil
	}
	if r.managed && !pause && !user {
		return errors.New("项目暂停中，请由用户按 P 启动")
	}
	if !pause && r.P.Info.Mode == "auto" {
		if _, ok := r.Config.Servers[o.Server]; o.Server == "" || !ok {
			return errors.New("请按 S 选择有效的比赛 MCP 服务")
		}
		if o.Unscheduled() {
			return errors.New("请按 S 设置比赛起止时间")
		}
		if time.Now().UnixMilli() >= o.End {
			return errors.New("赛程已结束，请按 S 核对时间")
		}
	}
	if e := r.P.SetPaused(pause, user); e != nil {
		return e
	}
	r.paused, r.hold = pause, pause
	o.Paused = pause
	r.syncSchedule(o)
	r.signal()
	return nil
}
