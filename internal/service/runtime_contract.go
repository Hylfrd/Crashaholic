package service

import (
	"context"

	autop "github.com/Hylfrd/Crashaholic/internal/auto"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	rt "github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

// projectRuntime is the consumer-side contract used by the daemon. Concrete
// manual and automatic runtimes live in their own packages and implement this
// interface; the host never assembles automatic components itself.
type projectRuntime interface {
	Project() *project.Project
	RuntimeConfig() settings.Config
	Close()

	Status() (map[string]any, error)
	Options() (rt.Options, error)
	SaveOptions(before, after rt.Options) error
	Busy() bool
	Held() bool

	PauseFromUI(bool) error
	TogglePause() error
	StopTurn(session string, turnID, startedMS int64) error
	SetSessionModel(session, profile string) error

	SendFiles(session, message string, uploads []project.Upload) (int64, error)
	Import(project.Input) (project.Challenge, bool, error)
	PrepareImport(project.Input, *project.Input) error
	Delegate(session, role, message string) (project.Session, error)
	Stop(session string) error
	Refresh(session string) (project.Session, error)
	ControlChallenge(id, action, detail string) error
	Configure(server, start, end string, writeups *bool) error
	Discover(context.Context) (contest.Discovery, error)
	ImportContestJSON(string) (settings.Config, error)

	Inbox(after int64) ([]project.Event, error)
	TokenUsage() (map[string]rt.SessionTokens, error)
	ProjectSummary(map[string]rt.SessionTokens) (rt.ProjectUsage, error)
	ActivityPreview(session string) (int64, int64, string, string, int64)
}

type automaticRuntime interface {
	AutoStatus() autop.Status
	AutoPolicy() (autop.Policy, error)
	SetAutoMaxActive(int) (autop.Policy, error)
	WakeAuto()
}

type manualRuntime interface {
	ConfirmFlag(flagID, status string) error
}
