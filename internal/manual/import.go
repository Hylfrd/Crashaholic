package manual

import (
	"errors"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

func (r *Runtime) PrepareImport(_ project.Input, existing *project.Input) error {
	if existing != nil && existing.Source != "" && existing.Source != "manual" {
		return errors.New("平台原件不能在本地覆盖")
	}
	return nil
}
