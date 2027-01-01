package manual

import (
	"errors"

	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func (r *Runtime) ValidateOptions(core *runtime.Engine, before, _, after runtime.Options, _ settings.Config) error {
	if (after.Start != before.Start || after.End != before.End) && !after.Unscheduled() {
		return errors.New("手动项目由用户启停，不设赛程")
	}
	if before.Server != after.Server {
		var bound bool
		if err := core.P.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id!='')", before.Server).Scan(&bound); err != nil {
			return err
		}
		if bound {
			return errors.New("已有平台题号关联，不能切换提交服务")
		}
	}
	return nil
}

func (r *Runtime) NormalizeOptions(_ *runtime.Engine, _, current runtime.Options, after *runtime.Options) {
	after.Paused = current.Paused
	after.ManualStart = false
}

func (r *Runtime) AfterOptionsSaved(_ *runtime.Engine, before, after runtime.Options) (*bool, bool) {
	if after.Paused && !before.Paused {
		hold := true
		return &hold, false
	}
	return nil, false
}

func (r *Runtime) SetPaused(core *runtime.Engine, pause, user, toggle bool, o runtime.Options) error {
	if toggle {
		pause = !o.Paused
	}
	if o.Paused == pause && (!pause || core.HeldUnlocked()) {
		return nil
	}
	if core.Managed() && !pause && !user {
		return errors.New("项目暂停中，请由用户按 P 启动")
	}
	if err := core.P.SetPaused(pause, user); err != nil {
		return err
	}
	o.Paused = pause
	core.ApplyRunState(pause, pause, o)
	return nil
}
