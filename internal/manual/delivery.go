package manual

import (
	"encoding/json"
	"errors"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
)

var (
	_ runtime.DeliveryController    = (*Runtime)(nil)
	_ runtime.ReceiptController     = (*Runtime)(nil)
	_ runtime.InputController       = (*Runtime)(nil)
	_ runtime.IngressController     = (*Runtime)(nil)
	_ runtime.EnvironmentController = (*Runtime)(nil)
	_ runtime.AccessController      = (*Runtime)(nil)
	_ runtime.FeatureController     = (*Runtime)(nil)
)

func (r *Runtime) LocalDelivery(_ *runtime.Engine, _ string) (bool, error) {
	return true, nil
}

func (r *Runtime) ManualSwitch() bool { return true }

func (r *Runtime) ReceiptPolicy() project.ReceiptPolicy {
	return project.ReceiptPolicy{DeliveredMaySubmit: true}
}

func (r *Runtime) PlatformInput(in project.Input) bool {
	return in.Source != "" && in.Source != "manual"
}

func (r *Runtime) PlatformChallenge(c project.Challenge) bool {
	return c.Source != "" && c.Source != "manual"
}

func (r *Runtime) ResumeMainOnUser() bool { return true }

func (r *Runtime) DefaultAttachmentMessage() string {
	return "请将这批附件登记为一道新题。"
}

func (r *Runtime) UserHelpEnabled() bool { return true }

func (r *Runtime) RequestEnvironment(core *runtime.Engine, sessionID, reason, staticSummary, requiredAccess string, _ bool) (map[string]any, error) {
	return core.RequestEnvironmentAsUser(sessionID, reason, staticSummary, requiredAccess)
}

func (r *Runtime) ValidateContestImport(core *runtime.Engine, o runtime.Options, servers map[string]json.RawMessage) error {
	if o.Server == "" || servers[o.Server] != nil {
		return nil
	}
	var bound bool
	if err := core.P.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id!='')", o.Server).Scan(&bound); err != nil {
		return err
	}
	if bound {
		return errors.New("已有平台题目，不能切换来源")
	}
	return nil
}
