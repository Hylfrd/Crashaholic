package auto

import (
	"errors"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

func (r *Runtime) PrepareImport(in project.Input, existing *project.Input) error {
	if existing == nil && in.ExternalID != "" {
		return errors.New("平台题号由比赛适配器维护")
	}
	if existing != nil && ((existing.Source != "" && existing.Source != "manual") || existing.ExternalID != "") {
		return errors.New("平台原件不能在本地覆盖")
	}
	return nil
}
