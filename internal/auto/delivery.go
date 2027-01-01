package auto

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
	_ runtime.StatusExtension       = (*Runtime)(nil)
	_ runtime.HintController        = (*Runtime)(nil)
)

func (r *Runtime) LocalDelivery(core *runtime.Engine, id string) (bool, error) {
	c, err := core.P.Challenge(id)
	return err == nil && (c.Source == "manual" || c.Source == "") && c.ExternalID == "", err
}

func (r *Runtime) ManualSwitch() bool { return false }

func (r *Runtime) ReceiptPolicy() project.ReceiptPolicy {
	return project.ReceiptPolicy{AnyCurrentSource: true}
}

func (r *Runtime) PlatformInput(in project.Input) bool {
	return (in.Source != "" && in.Source != "manual") || in.ExternalID != ""
}

func (r *Runtime) PlatformChallenge(c project.Challenge) bool {
	return (c.Source != "" && c.Source != "manual") || c.ExternalID != ""
}

func (r *Runtime) ResumeMainOnUser() bool { return false }

func (r *Runtime) DefaultAttachmentMessage() string { return "" }

func (r *Runtime) UserHelpEnabled() bool { return false }

func (r *Runtime) RequestEnvironment(core *runtime.Engine, sessionID, reason, staticSummary, requiredAccess string, ready bool) (map[string]any, error) {
	return core.RequestEnvironmentAsAutomatic(sessionID, reason, staticSummary, requiredAccess, ready)
}

func (r *Runtime) ValidateContestImport(_ *runtime.Engine, o runtime.Options, servers map[string]json.RawMessage) error {
	if !o.Paused {
		return errors.New("请先按 P 暂停项目再导入比赛配置，已填赛程会保留")
	}
	if o.Server != "" && servers[o.Server] == nil {
		return errors.New("请先在项目设置中取消现有服务绑定")
	}
	return nil
}
