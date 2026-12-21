package settings

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/pelletier/go-toml/v2"
)

// Update reloads an independent copy before applying a single validated edit.
// Only one TOML document is replaced; cancellation and errors leave it intact.
func Update(current Config, section string, edit func(*Config) error) (Config, error) {
	next, err := Load(current.Root)
	if err != nil {
		return current, err
	}
	if !reflect.DeepEqual(next, current) {
		return current, errors.New("配置已在外部更改，按 Esc 取消后用 R 重新加载")
	}
	if err := edit(&next); err != nil {
		return current, err
	}
	var doc any
	switch section {
	case "settings":
		doc = next.Limits
	case "tools":
		// Empty optional arrays are omitted by TOML. Keep the in-memory
		// snapshot equal to the next Load after the final item is removed.
		if len(next.Tools.ExtensionFiles) == 0 {
			next.Tools.ExtensionFiles = nil
		}
		if len(next.Tools.Disabled) == 0 {
			next.Tools.Disabled = nil
		}
		doc = next.Tools
	case "agents":
		doc = next.Agents
	case "providers":
		for id, p := range next.Providers {
			if e := p.Validate(id); e != nil {
				return current, e
			}
		}
		for _, m := range next.Models {
			if m.ProviderID != "" {
				if _, ok := next.Providers[m.ProviderID]; !ok {
					return current, errors.New("该提供商仍有关联的模型，请先切换或删除模型")
				}
			}
		}
		doc = next.Providers
	case "models":
		for _, role := range next.Agents {
			if _, ok := next.Models[role.Model]; !ok {
				return current, errors.New("模型仍由角色使用，请先重新绑定")
			}
		}
		doc = next.Models
	case "mcp":
		doc = next.Servers
	default:
		return current, errors.New("未知配置文件")
	}
	if err := saveDocument(current.Root, section, doc); err != nil {
		return current, err
	}
	return next, nil
}

func saveDocument(root, section string, doc any) error {
	data, err := toml.Marshal(doc)
	if err != nil {
		return err
	}
	if len(data) > 4<<20 {
		return errors.New("配置文件过大")
	}
	dir := filepath.Join(root, "config")
	f, err := os.CreateTemp(dir, "."+section+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, section+".toml")); err != nil {
		return err
	}
	return nil
}
