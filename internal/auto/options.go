package auto

import (
	"errors"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func (r *Runtime) ValidateOptions(core *runtime.Engine, before, _, after runtime.Options, _ settings.Config) error {
	if after.Server != before.Server && before.Server != "" {
		challenges, err := core.P.Challenges()
		if err != nil {
			return err
		}
		for _, challenge := range challenges {
			if challenge.ExternalID != "" && challenge.Source == before.Server {
				return errors.New("已有平台赛题，不能更换比赛来源")
			}
		}
	}
	return nil
}

func (r *Runtime) NormalizeOptions(_ *runtime.Engine, before, current runtime.Options, after *runtime.Options) {
	if after.Start != before.Start || after.End != before.End || after.Server != before.Server {
		after.Paused = after.Server == "" || after.Start <= 0 || after.End <= after.Start
		after.ManualStart = false
		return
	}
	after.Paused = current.Paused
	after.ManualStart = current.ManualStart
}

func (r *Runtime) AfterOptionsSaved(_ *runtime.Engine, _, _ runtime.Options) (*bool, bool) {
	hold := false
	return &hold, true
}

func (r *Runtime) SetPaused(core *runtime.Engine, pause, user, toggle bool, o runtime.Options) error {
	if toggle {
		pause = core.OpenForOptions(o)
	}
	if core.Managed() && !pause && !user {
		return errors.New("项目不在赛程中，请由用户按 P 启动")
	}
	var manualStart bool
	if !pause {
		if o.Server == "" || !core.Config.PlatformExists(o.Server) {
			return errors.New("请按 S 选择有效的比赛接入")
		}
		if !o.Unscheduled() {
			if o.Start <= 0 || o.End <= o.Start {
				return errors.New("请按 S 设置比赛起止时间")
			}
			now := time.Now().UnixMilli()
			if now >= o.End {
				return errors.New("赛程已结束，请按 S 核对时间")
			}
			manualStart = now < o.Start
		} else {
			manualStart = true
		}
	}
	if o.Paused == pause && o.ManualStart == manualStart {
		return nil
	}
	if err := core.P.SetAutoSchedule(pause, manualStart, user); err != nil {
		return err
	}
	o.Paused, o.ManualStart = pause, manualStart
	core.ClearScheduleConfirmations()
	core.ApplyRunState(pause, false, o)
	return nil
}
