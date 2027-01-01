package runtime

import (
	"encoding/json"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

// MainController owns the application-level definition of Main. The shared
// engine supplies execution and common tools, while the concrete mode runtime
// decides which instructions and mode-only capabilities Main receives.
type MainController interface {
	MainInstructions(*Engine, project.Session) string
	MemberInstructions(*Engine, project.Session) string
	MainTools(*Engine, project.Session) []tool.CoreTool
	RoleTools(*Engine, project.Session) []tool.CoreTool
	MainEdits(*Engine, project.Session, string, string, string) []tool.CoreTool
	MainTurnTools(*Engine, project.Session, Options, bool, string, string) []tool.CoreTool
}

// StartupController owns only the mode-dependent part of opening a project.
type StartupController interface {
	DefaultWriteups() bool
	PrepareOpen(*Engine, bool) error
}

// RunController answers whether ordinary project work is currently allowed.
// It does not execute work; the shared scheduler still owns queueing,
// cancellation, recovery, and concurrency.
type RunController interface {
	RunOpen(*Engine, Options) bool
}

// CompletionController owns the mode-specific meaning of progress, waiting,
// and completion. The shared engine owns the durable progress ledger.
type CompletionController interface {
	Completed(*Engine, *project.FlagProgress, int) bool
	WaitingStatus(*Engine, []project.Flag) string
}

// HintController identifies whether this application permits Main to spend
// platform score autonomously.
type HintController interface {
	AutonomousHints() bool
}

// DeliveryController owns the mode-specific interpretation of a locally
// reported candidate and whether the UI exposes the manual run switch.
type DeliveryController interface {
	LocalDelivery(*Engine, string) (bool, error)
	ManualSwitch() bool
}

type ReceiptController interface {
	ReceiptPolicy() project.ReceiptPolicy
}

type InputController interface {
	PlatformInput(project.Input) bool
	PlatformChallenge(project.Challenge) bool
}

type IngressController interface {
	ResumeMainOnUser() bool
	DefaultAttachmentMessage() string
}

type ConfirmationController interface {
	ClearPendingSchedule()
}

type EnvironmentController interface {
	RequestEnvironment(*Engine, string, string, string, string, bool) (map[string]any, error)
}

type AccessController interface {
	ValidateContestImport(*Engine, Options, map[string]json.RawMessage) error
}

type FeatureController interface {
	UserHelpEnabled() bool
}

type StatusExtension interface {
	AdditionalChallenges(*Engine) ([]map[string]any, error)
}

// OptionsController owns mode-specific validation and normalization around a
// shared, optimistic-concurrency options update.
type OptionsController interface {
	ValidateOptions(*Engine, Options, Options, Options, settings.Config) error
	NormalizeOptions(*Engine, Options, Options, *Options)
	AfterOptionsSaved(*Engine, Options, Options) (hold *bool, clearConfirm bool)
}

// PauseController is invoked while the shared engine's state mutex is held.
// It may update the project database and then call ApplyRunState.
type PauseController interface {
	SetPaused(*Engine, bool, bool, bool, Options) error
}

func (r *Engine) mainController() (MainController, bool) {
	if r == nil {
		return nil, false
	}
	controller, ok := r.app.(MainController)
	return controller, ok
}

func (r *Engine) startupController() (StartupController, bool) {
	if r == nil {
		return nil, false
	}
	controller, ok := r.app.(StartupController)
	return controller, ok
}

func (r *Engine) runController() (RunController, bool) {
	if r == nil {
		return nil, false
	}
	controller, ok := r.app.(RunController)
	return controller, ok
}

func (r *Engine) completionController() (CompletionController, bool) {
	if r == nil {
		return nil, false
	}
	controller, ok := r.app.(CompletionController)
	return controller, ok
}

func (r *Engine) autonomousHints() bool {
	if r == nil {
		return false
	}
	if controller, ok := r.app.(HintController); ok {
		return controller.AutonomousHints()
	}
	return r.modePolicy().AutonomousHints()
}

func (r *Engine) manualSwitch() bool {
	if controller, ok := r.app.(DeliveryController); ok {
		return controller.ManualSwitch()
	}
	return r.P.Info.Mode == "manual"
}

func (r *Engine) recordReceipt(id, status, receipt, ref string, nativeArgs map[string]bool) error {
	policy := project.ReceiptPolicy{DeliveredMaySubmit: r.P.Info.Mode == "manual"}
	if controller, ok := r.app.(ReceiptController); ok {
		policy = controller.ReceiptPolicy()
	}
	return r.P.RecordReceiptWithPolicy(id, status, receipt, ref, nativeArgs, policy)
}

func (r *Engine) platformInput(in project.Input) bool {
	local := in.Source == "" || in.Source == "manual"
	if controller, ok := r.app.(InputController); ok {
		return controller.PlatformInput(in)
	}
	return !local || (r.P.Info.Mode == "auto" && in.ExternalID != "")
}

func (r *Engine) platformChallenge(c project.Challenge) bool {
	if controller, ok := r.app.(InputController); ok {
		return controller.PlatformChallenge(c)
	}
	return (c.Source != "" && c.Source != "manual") || (r.P.Info.Mode == "auto" && c.ExternalID != "")
}

func (r *Engine) resumeMainOnUser() bool {
	if controller, ok := r.app.(IngressController); ok {
		return controller.ResumeMainOnUser()
	}
	return r.P.Info.Mode == "manual"
}

func (r *Engine) defaultAttachmentMessage() string {
	if controller, ok := r.app.(IngressController); ok {
		return controller.DefaultAttachmentMessage()
	}
	if r.P.Info.Mode == "manual" {
		return "请将这批附件登记为一道新题。"
	}
	return ""
}

func (r *Engine) clearApplicationConfirmations() {
	if controller, ok := r.app.(ConfirmationController); ok {
		controller.ClearPendingSchedule()
	}
}

func (r *Engine) validateContestImport(o Options, servers map[string]json.RawMessage) error {
	if controller, ok := r.app.(AccessController); ok {
		return controller.ValidateContestImport(r, o, servers)
	}
	return nil
}

func (r *Engine) userHelpEnabled() bool {
	if controller, ok := r.app.(FeatureController); ok {
		return controller.UserHelpEnabled()
	}
	return r.P.Info.Mode == "manual"
}

// ApplyRunState publishes a mode controller's already-persisted pause/window
// decision to the neutral execution loops. Caller holds Engine.mu.
func (r *Engine) ApplyRunState(paused, hold bool, o Options) {
	r.paused = paused
	r.hold = hold
	r.syncSchedule(o)
	r.signal()
}

// ClearScheduleConfirmations clears only application-level pending choices.
func (r *Engine) ClearScheduleConfirmations() { r.clearPendingSchedule() }

// HeldUnlocked is for PauseController calls made under Engine.mu.
func (r *Engine) HeldUnlocked() bool { return r.hold }

// OpenForOptions evaluates the injected run controller without taking a lock.
func (r *Engine) OpenForOptions(o Options) bool { return r.runOpen(o) }

// Managed reports whether this engine was opened by the long-lived service.
func (r *Engine) Managed() bool { return r.managed }
