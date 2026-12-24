package settings

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Update reloads an independent copy before applying a single validated edit.
func Update(current Config, section string, edit func(*Config) error) (Config, error) {
	next, err := Load(current.Root)
	if err != nil {
		return current, err
	}
	if !reflect.DeepEqual(next, current) {
		if section == "tools" {
			return current, errors.New("配置已由其他窗口修改，请退出工具管理后重新进入")
		}
		return current, errors.New("配置已在外部更改，请退出设置后重新进入")
	}
	if err := edit(&next); err != nil {
		return current, err
	}
	var doc any
	switch section {
	case "settings":
		next.Limits.Proxy = strings.TrimSpace(next.Limits.Proxy)
		if err := next.Limits.validate(); err != nil {
			return current, err
		}
		doc = next.Limits
	case "tools":
		if err := next.Tools.validate(); err != nil {
			return current, err
		}
		for i := range next.Tools.List {
			v := &next.Tools.List[i]
			if len(v.Args) == 0 {
				v.Args = nil
			}
			if len(v.Members) == 0 {
				v.Members = nil
			}
			if len(v.Allow) == 0 {
				v.Allow = nil
			}
		}
		if len(next.Tools.List) == 0 {
			next.Tools.List = nil
		}
		if len(next.Tools.Manuals) == 0 {
			next.Tools.Manuals = nil
		}
		if len(next.Tools.Environment) == 0 {
			next.Tools.Environment = nil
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
			if _, used := current.Models[role.Model]; !used {
				continue
			}
			if _, ok := next.Models[role.Model]; !ok {
				return current, errors.New("模型仍由角色使用，请先重新绑定")
			}
		}
		doc = next.Models
	case "mcp":
		doc = next.Servers
	case "search":
		if err := next.Search.Validate(); err != nil {
			return current, err
		}
		next.Search.BaseURL = strings.TrimRight(strings.TrimSpace(next.Search.BaseURL), "/")
		doc = next.Search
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
	if len(data) == 0 {
		err := os.Remove(filepath.Join(dir, section+".toml"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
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
