package runtime

import (
	"context"
	"errors"
	"time"
	_ "time/tzdata"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

type Options struct {
	WebSearch    bool   `json:"web_search"`
	Zone         string `json:"timezone"`
	Server       string `json:"server"`
	Start        int64  `json:"start_ms"`
	End          int64  `json:"end_ms"`
	Writeups     bool   `json:"writeups"`
	GPTHelper    bool   `json:"gpt_helper"`
	GeminiHelper bool   `json:"gemini_helper"`
	Paused       bool   `json:"paused"`
	ManualStart  bool   `json:"manual_start"`
}

func (r *Engine) Options() (Options, error) {
	var o Options
	err := r.P.DB.QueryRow("SELECT server,start_ms,end_ms,writeups,paused,zone,web_search,manual_start,gpt_helper,gemini_helper FROM options").Scan(&o.Server, &o.Start, &o.End, &o.Writeups, &o.Paused, &o.Zone, &o.WebSearch, &o.ManualStart, &o.GPTHelper, &o.GeminiHelper)
	return o, err
}
func (r *Engine) Configure(server, start, end string, wp *bool) error {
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
func (r *Engine) SaveOptions(before, after Options) error {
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
	if (after.Start != 0 || after.End != 0) && (after.Start <= 0 || after.End <= after.Start) {
		return errors.New("请填写完整赛程，结束时间须晚于开始时间")
	}
	// A user may register a new platform while this project is open. Refresh
	// the access catalogs on explicit binding, not the run switch. In-memory
	// configurations from tests and embedding callers remain valid fallbacks.
	activeConfig := r.Config
	if r.managed && after.Server != "" && before.Server != after.Server {
		if len(r.active) > 0 {
			return errors.New("请在当前会话结束后切换比赛接入")
		}
		latest, e := settings.Load(r.Config.Root)
		if e != nil {
			return e
		}
		if latest.PlatformExists(after.Server) {
			activeConfig = latest
		}
	}
	validPlatform := activeConfig.PlatformExists(after.Server)
	if kind, _ := settings.SplitPlatformKey(after.Server); kind == settings.AccessAdapter {
		validPlatform = r.PlatformExists(after.Server)
	}
	if after.Server != "" && !validPlatform {
		return errors.New("请选择有效的比赛接入")
	}
	optionsController, controlledOptions := r.app.(OptionsController)
	if controlledOptions {
		if err := optionsController.ValidateOptions(r, before, current, after, activeConfig); err != nil {
			return err
		}
	} else if r.P.Info.Mode == "manual" && (after.Start != before.Start || after.End != before.End) && !after.Unscheduled() {
		return errors.New("手动项目由用户启停，不设赛程")
	}
	if !controlledOptions {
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
	}
	if controlledOptions {
		optionsController.NormalizeOptions(r, before, current, &after)
	} else if r.P.Info.Mode == "auto" {
		// Editing the clock or platform returns the project to time-window
		// control. Other edits preserve an active manual override.
		if after.Start != before.Start || after.End != before.End || after.Server != before.Server {
			after.Paused = after.Server == "" || after.Start <= 0 || after.End <= after.Start
			after.ManualStart = false
		} else {
			after.Paused = current.Paused
			after.ManualStart = current.ManualStart
		}
	} else {
		after.Paused = current.Paused
		after.ManualStart = false
	}
	_, err = r.P.DB.Exec("UPDATE options SET server=?,start_ms=?,end_ms=?,writeups=?,zone=?,paused=?,web_search=?,manual_start=?,gpt_helper=?,gemini_helper=? WHERE id=1", after.Server, after.Start, after.End, after.Writeups, after.Zone, after.Paused, after.WebSearch, after.ManualStart, after.GPTHelper, after.GeminiHelper)
	if err != nil {
		return err
	}
	if activeConfig.Root == r.Config.Root {
		r.Config = activeConfig
	}
	if err = r.ensurePlatformBindings(after.Server); err != nil {
		return err
	}
	if controlledOptions {
		hold, clear := optionsController.AfterOptionsSaved(r, before, after)
		if hold != nil {
			r.hold = *hold
		}
		if clear {
			r.clearPendingSchedule()
		}
	} else if r.P.Info.Mode == "auto" {
		r.hold = false
		r.clearPendingSchedule()
	} else if after.Paused && !before.Paused {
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
	// An unscheduled automatic project can still be opened explicitly by the
	// user. Manual start remains an override until the user closes it again.
	if o.ManualStart && o.Unscheduled() {
		return true
	}
	if o.Server == "" || o.Start <= 0 || o.End <= o.Start {
		return false
	}
	now := time.Now().UnixMilli()
	if now >= o.End {
		return false
	}
	if o.ManualStart {
		return true
	}
	return now >= o.Start
}

func (o Options) Unscheduled() bool { return o.Start == 0 && o.End == 0 }

func (r *Engine) runOpen(o Options) bool {
	if controller, ok := r.runController(); ok {
		return controller.RunOpen(r, o)
	}
	return o.InWindow(r.P.Info.Mode)
}

// Caller holds mu. Preserve interrupted work so rescheduling remains reversible.
func (r *Engine) syncSchedule(o Options) {
	ready := r.runOpen(o)
	if ready != r.windowOpen {
		r.windowOpen = ready
		if ready {
			r.windowCtx, r.endWindow = context.WithCancel(r.ctx)
		} else {
			r.endWindow()
			r.stopJobs("", "")
			r.stopIdleMCP("", "")
		}
		r.signal()
	}
	for _, v := range r.active {
		if r.hold || (!ready && v.session.Role != "main") || (v.session.Role == "writeup" && !o.Writeups) {
			v.cancel(agent.AbortPausedByUser)
		}
	}
}
func (r *Engine) Schedule(start, end string) error { return r.Configure("", start, end, nil) }

func (o Options) connectedWindow(mode string) bool {
	return o.Server != "" && o.InWindow(mode)
}
func (r *Engine) live(server string) bool {
	o, e := r.Options()
	return e == nil && o.Server == server && r.runOpen(o)
}

func (r *Engine) Pause(pause bool) error {
	return r.setPaused(pause, false, false)
}

// PauseFromUI receives the explicit start/stop key in the local terminal.
func (r *Engine) PauseFromUI(pause bool) error {
	return r.setPaused(pause, true, false)
}

// TogglePause serializes key presses with dispatch, regardless of client snapshots.
func (r *Engine) TogglePause() error { return r.setPaused(false, true, true) }
func (r *Engine) setPaused(pause, user, toggle bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.Options()
	if err != nil {
		return err
	}
	if controller, ok := r.app.(PauseController); ok {
		return controller.SetPaused(r, pause, user, toggle, o)
	}
	if r.P.Info.Mode == "auto" {
		if toggle {
			pause = o.InWindow("auto")
		}
		return r.setAutoPausedLocked(o, pause, user)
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
	if e := r.P.SetPaused(pause, user); e != nil {
		return e
	}
	r.paused, r.hold = pause, pause
	o.Paused = pause
	r.syncSchedule(o)
	r.signal()
	return nil
}

// setAutoPausedLocked applies the automatic project's manual override:
// starting before Start forces the window open, while stopping forces it
// closed even during the normal window. The clock resumes control after End
// or after the schedule is edited.
func (r *Engine) setAutoPausedLocked(o Options, pause, user bool) error {
	if r.managed && !pause && !user {
		return errors.New("项目不在赛程中，请由用户按 P 启动")
	}
	var manualStart bool
	if !pause {
		if o.Server == "" {
			return errors.New("请按 S 选择有效的比赛接入")
		}
		if !r.PlatformExists(o.Server) {
			return errors.New("请按 S 选择有效的比赛接入")
		}
		if o.Unscheduled() {
			manualStart = true
		} else if o.Start <= 0 || o.End <= o.Start {
			return errors.New("请按 S 设置比赛起止时间")
		} else {
			now := time.Now().UnixMilli()
			if now >= o.End {
				return errors.New("赛程已结束，请按 S 核对时间")
			}
			manualStart = now < o.Start
		}
	}
	if o.Paused == pause && o.ManualStart == manualStart {
		return nil
	}
	if err := r.P.SetAutoSchedule(pause, manualStart, user); err != nil {
		return err
	}
	r.paused = pause
	r.hold = false
	o.Paused, o.ManualStart = pause, manualStart
	r.clearPendingSchedule()
	r.syncSchedule(o)
	r.signal()
	return nil
}
