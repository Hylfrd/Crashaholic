// Command migrate-sub2api consolidates the three original gateway entries.
package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/pelletier/go-toml/v2"
)

const (
	target   = "sub2api"
	selected = "sub2api/ccode/deepseek-v4.1-flash"
)

var groups = []string{"sub2api-ccode", "sub2api-deepseek", "sub2api-gpt"}
var roles = []string{"main", "triage", "command", "solver", "writeup"}

func main() {
	root := flag.String("root", "", "ctfagent data root")
	apply := flag.Bool("apply", false, "back up and replace config; default is a read-only preview")
	flag.Parse()
	if *root == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	result, e := migrate(*root, *apply)
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
	fmt.Println(result)
}

// Preview must not call settings.Load: it creates missing defaults on disk.
func documents(dir string, c *settings.Config, write bool) error {
	for file, doc := range map[string]any{"models.toml": &c.Models, "providers.toml": &c.Providers, "agents.toml": &c.Agents} {
		path := filepath.Join(dir, file)
		if write {
			b, e := toml.Marshal(doc)
			if e != nil {
				return fmt.Errorf("无法序列化 %s", file)
			}
			if e = os.WriteFile(path, b, 0600); e != nil {
				return e
			}
		} else {
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			if e = toml.NewDecoder(bytes.NewReader(b)).DisallowUnknownFields().Decode(doc); e != nil {
				return fmt.Errorf("请检查 %s 格式", file)
			}
		}
	}
	return nil
}

func plan(root string) (settings.Config, string, int, error) {
	c := settings.Config{Root: root}
	abort := func(reason string) (settings.Config, string, int, error) {
		return settings.Config{}, "", 0, errors.New(reason)
	}
	if err := documents(filepath.Join(root, "config"), &c, false); err != nil {
		return abort("无法读取现有的模型、角色或提供商配置")
	}
	if _, exists := c.Providers[target]; exists {
		return abort("已存在 sub2api，未覆盖")
	}
	var merged settings.Provider
	var secret string
	for i, id := range groups {
		p, ok := c.Providers[id]
		if !ok || p.Validate(id) != nil {
			return abort("缺少有效提供商 " + id)
		}
		if (id == "sub2api-gpt" && p.Protocol != "openai-responses") || (id != "sub2api-gpt" && p.Protocol != "openai") {
			return abort("原配置的协议与预期不符")
		}
		key, e := settings.ReadCredential(root, id, p.Endpoint())
		if e != nil || key == "" {
			return abort("无法读取 " + id + " 已绑定的凭据")
		}
		if i == 0 {
			merged = p
			secret = key
		}
		if p.BaseURL != merged.BaseURL || p.Proxy != merged.Proxy || p.Key != merged.Key || key != secret {
			return abort("各组的地址、代理或凭据不一致，未合并")
		}
	}
	merged.Label = "Sub2API"
	if existing, e := settings.ReadCredential(root, target, merged.Endpoint()); e != nil || existing != "" {
		return abort("目标凭据已存在或不可读")
	}
	remap := map[string]string{}
	for alias, m := range maps.Clone(c.Models) {
		if m.ProviderID != groups[0] && m.ProviderID != groups[1] && m.ProviderID != groups[2] {
			continue
		}
		dest := target + "/" + m.Name
		if strings.TrimSpace(m.Name) == "" {
			return abort("存在空模型 ID")
		}
		if _, ok := c.Models[dest]; ok {
			return abort("模型名发生冲突，未合并")
		}
		remap[alias] = dest
		m.Protocol = c.Providers[m.ProviderID].Protocol
		m.ProviderID = target
		m.Window = 128
		m.Vision = true
		c.Models[dest] = m
		delete(c.Models, alias)
	}
	if m, ok := c.Models[selected]; !ok || m.ProviderID != target {
		return abort("缺少指定的 ccode Flash 模型")
	}
	c.Providers[target] = merged
	for _, id := range groups {
		delete(c.Providers, id)
	}
	for id, r := range c.Agents {
		if v, ok := remap[r.Model]; ok {
			r.Model = v
			c.Agents[id] = r
		}
	}
	for _, id := range roles {
		r, ok := c.Agents[id]
		if !ok {
			return abort("缺少角色 " + id)
		}
		r.Model = selected
		r.Window = 128
		c.Agents[id] = r
	}
	usedDefault := false
	for _, r := range c.Agents {
		usedDefault = usedDefault || r.Model == "default"
	}
	if m := c.Models["default"]; !usedDefault && m.Name == "" && m.ProviderID == "" && m.BaseURL == "" {
		delete(c.Models, "default")
	}
	return c, secret, len(remap), nil
}

// snapshot also rejects symlinks and special files before any copy or rewrite.
func snapshot(dir string) (map[string][32]byte, error) {
	m := make(map[string][32]byte)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			m[path] = [32]byte{}
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.New("配置目录中存在链接或特殊文件，未迁移")
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		m[path] = sha256.Sum256(b)
		return nil
	})
	return m, err
}

func verify(root string, key string, expected int) error {
	c, e := settings.Load(root)
	if e != nil {
		return errors.New("迁移后的配置无法加载")
	}
	n := 0
	for id, m := range c.Models {
		if m.ProviderID != target {
			continue
		}
		cfg, e := c.Profile(id)
		if e != nil || cfg.Provider() != m.Protocol || cfg.APIKey != key || cfg.Model != m.Name || id != target+"/"+m.Name {
			return errors.New("模型协议或凭据校验失败")
		}
		n++
	}
	if n != expected {
		return errors.New("合并后模型数量不匹配")
	}
	for _, id := range roles {
		cfg, e := c.Model(id)
		if e != nil || c.Agents[id].Model != selected || cfg.CompactionWindow() != 128000 {
			return errors.New("角色默认配置校验失败")
		}
	}
	return nil
}

func migrate(root string, apply bool) (string, error) {
	root, e := filepath.Abs(root)
	if e != nil {
		return "", e
	}
	live := filepath.Join(root, "config")
	initial, e := snapshot(live)
	if e != nil {
		return "", e
	}
	c, secret, n, e := plan(root)
	if e != nil {
		return "", e
	}
	report := fmt.Sprintf("Sub2API · 3 → 1 · %d 个模型 · 5 个角色 · %s · 128K", n, selected)
	if !apply {
		return "预览 " + report, nil
	}

	stage, e := os.MkdirTemp(root, ".sub2api-stage-")
	if e != nil {
		return "", e
	}
	defer os.RemoveAll(stage)
	draft := filepath.Join(stage, "config")
	if e = os.CopyFS(draft, os.DirFS(live)); e != nil {
		return "", e
	}
	// CopyFS applies the process umask. Restore original modes on the private copy.
	if e = filepath.WalkDir(draft, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(draft, path)
		if err != nil {
			return err
		}
		src, err := os.Stat(filepath.Join(live, rel))
		if err != nil {
			return err
		}
		return os.Chmod(path, src.Mode().Perm())
	}); e != nil {
		return "", e
	}
	if e = documents(draft, &c, true); e != nil {
		return "", e
	}
	if e = settings.SaveCredential(stage, target, c.Providers[target].Endpoint(), secret); e != nil {
		return "", e
	}
	for _, id := range groups {
		if e = settings.DeleteCredential(stage, id); e != nil {
			return "", e
		}
	}
	if e = verify(stage, secret, n); e != nil {
		return "", e
	}
	current, e := snapshot(live)
	if e != nil || !maps.Equal(initial, current) {
		return "", errors.New("配置已被修改，请重新预览")
	}
	backup, e := os.MkdirTemp(root, "sub2api-backup-")
	if e != nil {
		return "", e
	}
	old := filepath.Join(backup, "config")
	if e = os.Rename(live, old); e != nil {
		return "", e
	}
	rollback := func(cause error) (string, error) {
		if err := os.Rename(old, live); err != nil {
			return "", fmt.Errorf("请从 %s 恢复旧配置", old)
		}
		return "", cause
	}
	if e = os.Rename(draft, live); e != nil {
		return rollback(e)
	}
	if e = verify(root, secret, n); e != nil {
		if err := os.Rename(live, draft); err != nil {
			return "", fmt.Errorf("回读失败，原配置存放在 %s", old)
		}
		return rollback(e)
	}
	return "已应用 " + report + "\n备份 " + old, nil
}
