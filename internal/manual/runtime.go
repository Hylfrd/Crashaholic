// Package manual owns the application runtime used by manual projects.
package manual

import (
	"context"
	"errors"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

// Runtime is the manual-project control layer. The embedded runtime is the
// shared execution engine; manual-specific decisions will be moved into this
// package rather than added to the engine.
type Runtime struct {
	*runtime.Engine
}

func Open(parent context.Context, p *project.Project, cfg settings.Config, run runtime.Runner) (*Runtime, error) {
	var app *Runtime
	_, err := runtime.OpenWithApplication(parent, p, cfg, run, func(core *runtime.Engine) runtime.Application {
		app = &Runtime{Engine: core}
		return app
	})
	if err != nil {
		return nil, err
	}
	return app, nil
}

func OpenPaused(parent context.Context, p *project.Project, cfg settings.Config, run runtime.Runner) (*Runtime, error) {
	var app *Runtime
	_, err := runtime.OpenPausedWithApplication(parent, p, cfg, run, func(core *runtime.Engine) runtime.Application {
		app = &Runtime{Engine: core}
		return app
	})
	if err != nil {
		return nil, err
	}
	return app, nil
}

// Wrap exposes an already-created execution engine as a manual runtime.
func Wrap(core *runtime.Engine) *Runtime {
	return &Runtime{Engine: core}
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

func (r *Runtime) ConfirmFlag(flagID, status string) error {
	if r == nil || r.Engine == nil {
		return errors.New("manual runtime is unavailable")
	}
	if status != "ACCEPTED" && status != "REJECTED" {
		return errors.New("manual verdict must be accepted or rejected")
	}
	return r.P.SetFlagStatus(flagID, status, "user")
}
