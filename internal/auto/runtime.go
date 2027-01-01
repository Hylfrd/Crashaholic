package auto

import (
	"context"
	"errors"
	"sync"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

// Runtime is the automatic-project control layer. The embedded engine owns
// neutral session, turn and storage execution; the automatic coordinator is
// private to this runtime.
type Runtime struct {
	*runtime.Engine
	coordinator  *Coordinator
	confirmMu    sync.Mutex
	pendingSched pendingScheduleConfirmation
}

func Open(parent context.Context, p *project.Project, cfg settings.Config, run runtime.Runner) (*Runtime, error) {
	return open(parent, p, cfg, run, false)
}

func OpenPaused(parent context.Context, p *project.Project, cfg settings.Config, run runtime.Runner) (*Runtime, error) {
	return open(parent, p, cfg, run, true)
}

func open(parent context.Context, p *project.Project, cfg settings.Config, run runtime.Runner, paused bool) (*Runtime, error) {
	var app *Runtime
	factory := func(core *runtime.Engine) runtime.Application {
		app = &Runtime{Engine: core}
		return app
	}
	var (
		core *runtime.Engine
		err  error
	)
	if paused {
		core, err = runtime.OpenPausedWithApplication(parent, p, cfg, run, factory)
	} else {
		core, err = runtime.OpenWithApplication(parent, p, cfg, run, factory)
	}
	if err != nil {
		return nil, err
	}
	if app == nil || core == nil {
		return nil, errors.New("automatic runtime was not initialized")
	}
	coordinator, err := New(parent, core)
	if err != nil {
		core.Close()
		return nil, err
	}
	app.coordinator = coordinator
	coordinator.Start()
	return app, nil
}

// Wrap exposes an engine without creating a coordinator. This is useful for
// embedding callers and focused tests that exercise only shared execution.
func Wrap(core *runtime.Engine) *Runtime {
	return &Runtime{Engine: core}
}

func (r *Runtime) Close() {
	if r == nil {
		return
	}
	if r.coordinator != nil {
		r.coordinator.Close()
		r.coordinator = nil
	}
	if r.Engine != nil {
		r.Engine.Close()
	}
}

func (r *Runtime) Project() *project.Project {
	if r == nil || r.Engine == nil {
		return nil
	}
	return r.P
}

func (r *Runtime) RuntimeConfig() settings.Config {
	if r == nil || r.Engine == nil {
		return settings.Config{}
	}
	return r.Config
}

func (r *Runtime) AutoStatus() Status {
	if r == nil || r.coordinator == nil {
		return Status{State: "inactive"}
	}
	return r.coordinator.Status()
}

func (r *Runtime) AutoPolicy() (Policy, error) {
	if r == nil || r.coordinator == nil {
		return Policy{}, errors.New("automatic coordinator is not running")
	}
	return r.coordinator.Policy()
}

func (r *Runtime) SetAutoMaxActive(maxActive int) (Policy, error) {
	if r == nil || r.coordinator == nil {
		return Policy{}, errors.New("automatic coordinator is not running")
	}
	return r.coordinator.SetMaxActive(maxActive)
}

func (r *Runtime) WakeAuto() {
	if r != nil && r.coordinator != nil {
		r.coordinator.Wake()
	}
}
