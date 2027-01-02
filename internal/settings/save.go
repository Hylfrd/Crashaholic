package settings

import (
	"errors"
	"fmt"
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
		return current, errors.New("配置已在外部更改，请退出设置后重新进入")
	}
	if err := edit(&next); err != nil {
		return current, err
	}
	applyCredentialEnvDefaults(&next)
	var doc any
	switch section {
	case "settings":
		next.Limits.Proxy = strings.TrimSpace(next.Limits.Proxy)
		if err := next.Limits.validate(); err != nil {
			return current, err
		}
		doc = next.Limits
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
			for _, profile := range role.RouteModels() {
				if _, used := current.Models[profile]; !used {
					continue
				}
				if _, ok := next.Models[profile]; !ok {
					return current, errors.New("模型仍由角色使用，请先重新绑定")
				}
			}
		}
		doc = next.Models
	case "mcp":
		for id, server := range next.Servers {
			if server.URLEnv != "" && !ValidEnvName(server.URLEnv) {
				return current, fmt.Errorf("%s 的地址环境变量名无效", id)
			}
			if server.TokenEnv != "" && !ValidEnvName(server.TokenEnv) {
				return current, fmt.Errorf("%s 的 Token 环境变量名无效", id)
			}
			if server.Token != "" {
				if normalized, err := normalizeSecret("MCP Token", server.Token); err != nil || normalized == "" {
					return current, fmt.Errorf("%s 的本地 Token 格式无效", id)
				}
			}
		}
		doc = next.Servers
	case "api":
		for id, profile := range next.APIs {
			profile.Normalize()
			if err := profile.Validate(id); err != nil {
				return current, err
			}
			next.APIs[id] = profile
		}
		doc = next.APIs
	case "sdk":
		for id, profile := range next.SDKs {
			profile.Normalize()
			if err := profile.Validate(id); err != nil {
				return current, err
			}
			next.SDKs[id] = profile
		}
		doc = next.SDKs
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
		err = f.Chmod(0600)
		if err == nil {
			err = f.Sync()
		}
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, section+".toml")); err != nil {
		return err
	}
	return nil
}
