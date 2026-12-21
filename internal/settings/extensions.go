package settings

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/internal/toolmcp"
	"github.com/Autumn-27/norma/skill"
	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"
)

// Entries added in settings live outside imported, versioned packages.
const LocalTools = "tools.local.toml"

type Package struct {
	Schema       int              `toml:"schema_version"`
	ID           string           `toml:"id"`
	Version      string           `toml:"version,omitempty"`
	Platform     string           `toml:"platform,omitempty"`
	Roles        []string         `toml:"roles"`
	Python       string           `toml:"python,omitempty"`
	Capabilities []Capability     `toml:"capability,omitempty"`
	Skills       []SkillRef       `toml:"skill,omitempty"`
	Servers      []toolmcp.Server `toml:"mcp,omitempty"`
}
type Capability struct {
	ID       string   `toml:"id"`
	Summary  string   `toml:"summary"`
	Commands []string `toml:"commands,omitempty"`
	Modules  []string `toml:"modules,omitempty"`
	Python   string   `toml:"python,omitempty"`
	Roles    []string `toml:"roles,omitempty"`
}
type SkillRef struct {
	Path  string   `toml:"path"`
	Roles []string `toml:"roles,omitempty"`
}
type Extension struct {
	Key, Kind, Name, Description, Path string
	Problem                            string
	Roles                              []string
	Disabled                           bool
	Capability                         *Capability
	Skill                              *skill.Skill
	Server                             *toolmcp.Server
}
type Bundle struct {
	File string
	Package
	Entries []Extension
	Problem string
}

var validID = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
var moduleID = regexp.MustCompile("^[A-Za-z_][A-Za-z_0-9]*$")

func (c Config) ExtensionPath(file string) string {
	if filepath.IsAbs(file) {
		return filepath.Clean(file)
	}
	return filepath.Join(c.Root, "config", file)
}

func smallFile(f *os.File, max int64) ([]byte, error) {
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > max {
		return nil, errors.New("文件无效或过大")
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if int64(len(data)) > max {
		return nil, errors.New("文件过大")
	}
	return data, err
}

func readSkill(dir, file string, local bool) (skill.Skill, error) {
	var s skill.Skill
	if filepath.Base(file) != "SKILL.md" {
		return s, errors.New("请选择 SKILL.md")
	}
	var f *os.File
	var err error
	if local && filepath.IsAbs(file) {
		f, err = os.Open(file)
	} else {
		if !filepath.IsLocal(file) {
			return s, errors.New("Skill 必须在包内")
		}
		f, err = os.OpenInRoot(dir, file)
	}
	if err != nil {
		return s, err
	}
	data, err := smallFile(f, 128<<10)
	if err != nil {
		return s, err
	}
	// Parse only the declared file. Loading a whole directory would also
	// discover unrelated Markdown and silently replace duplicate names.
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	header, body, found := strings.Cut(strings.TrimPrefix(text, "---\n"), "\n---\n")
	if !strings.HasPrefix(text, "---\n") || !found || yaml.Unmarshal([]byte(header), &s) != nil || !validID.MatchString(s.Name) || strings.TrimSpace(s.Description) == "" || len(s.Description) > 2048 || strings.TrimSpace(body) == "" {
		return skill.Skill{}, errors.New("Skill 需要有效的 name、description 和正文")
	}
	s.Instructions = strings.TrimSpace(body)
	s.Dir = filepath.Dir(f.Name())
	s.MCPs = nil
	return s, nil
}

func rolesOf(roles, parent []string) ([]string, error) {
	if roles == nil {
		roles = parent
	}
	if len(roles) == 0 {
		return nil, errors.New("角色不能为空")
	}
	for _, r := range roles {
		if !slices.Contains(parent, r) {
			return nil, fmt.Errorf("未授权角色 %q", r)
		}
	}
	return roles, nil
}

func (c Config) LocalPackage() (Package, error) {
	path := c.ExtensionPath(LocalTools)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return Package{Schema: 1, ID: "local", Roles: []string{"main", "triage", "command", "solver", "writeup"}}, nil
	}
	return readPackage(path)
}

func readPackage(path string) (Package, error) {
	var p Package
	f, err := os.Open(path)
	if err != nil {
		return p, err
	}
	data, err := smallFile(f, 1<<20)
	if err != nil {
		return p, err
	}
	if err = toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&p); err != nil {
		return p, errors.New("工具清单 TOML 格式错误或包含未知字段")
	}
	return p, nil
}

func (c Config) bundle(file string, p Package, allowMissing bool) (Bundle, error) {
	b := Bundle{File: file, Package: p}
	local := file == LocalTools
	if p.Schema != 1 || !validID.MatchString(p.ID) || local != (p.ID == "local") {
		return b, errors.New("清单版本或包名无效，local 为保留名称")
	}
	if p.Platform != "" && p.Platform != runtime.GOOS+"-"+runtime.GOARCH {
		return b, fmt.Errorf("仅适用于 %s", p.Platform)
	}
	if len(p.Roles) == 0 {
		return b, errors.New("包需要明确指定角色")
	}
	if _, err := rolesOf(p.Roles, []string{"main", "triage", "command", "solver", "writeup"}); err != nil {
		return b, err
	}
	dir := filepath.Dir(c.ExtensionPath(file))
	seen := map[string]bool{}
	add := func(e Extension) error {
		if seen[e.Key] {
			return fmt.Errorf("重复条目 %s", e.Key)
		}
		seen[e.Key] = true
		e.Key = p.ID + "/" + e.Key
		e.Disabled = slices.Contains(c.Tools.Disabled, e.Key) || slices.Contains(c.Tools.Disabled, p.ID)
		e.Disabled = e.Disabled || (e.Skill != nil && c.Tools.DisableSkills) || (e.Server != nil && c.Tools.DisableMCP) || (e.Capability != nil && c.Tools.DisableShell)
		var err error
		e.Roles, err = rolesOf(e.Roles, p.Roles)
		if err != nil {
			return err
		}
		b.Entries = append(b.Entries, e)
		return nil
	}
	for _, v := range p.Capabilities {
		if !validID.MatchString(v.ID) || strings.TrimSpace(v.Summary) == "" || len(v.Summary) > 1024 || len(v.Commands)+len(v.Modules) == 0 {
			return b, errors.New("能力需要 ID、用途和入口")
		}
		for _, cmd := range v.Commands {
			if strings.TrimSpace(cmd) == "" || strings.ContainsAny(cmd, "\r\n\x00") || (!filepath.IsAbs(cmd) && filepath.Base(cmd) != cmd) {
				return b, errors.New("命令仅支持可执行名或绝对路径")
			}
		}
		for _, m := range v.Modules {
			if !moduleID.MatchString(m) {
				return b, errors.New("请使用 Python 顶层模块名")
			}
		}
		if v.Python == "" {
			v.Python = c.Tools.Python
		}
		if v.Python == "" {
			v.Python = p.Python
		}
		if v.Python == "" {
			v.Python = "python3"
		}
		if len(v.Modules) > 0 && (strings.TrimSpace(v.Python) == "" || strings.ContainsAny(v.Python, "\x00\r\n") || !filepath.IsAbs(v.Python) && filepath.Base(v.Python) != v.Python) {
			return b, errors.New("解释器应为命令名或绝对路径")
		}
		kind := "CLI"
		if len(v.Modules) > 0 {
			kind = "Python"
		}
		if err := add(Extension{Key: "cap/" + v.ID, Name: v.ID, Description: v.Summary, Kind: kind, Roles: v.Roles, Capability: &v}); err != nil {
			return b, err
		}
	}
	for index, ref := range p.Skills {
		s, err := readSkill(dir, ref.Path, local)
		if err != nil {
			if allowMissing && local {
				if e := add(Extension{Key: fmt.Sprintf("missing/%d", index), Kind: "Skill", Name: filepath.Base(filepath.Dir(ref.Path)), Path: ref.Path, Roles: ref.Roles, Problem: err.Error()}); e != nil {
					return b, e
				}
				continue
			}
			return b, fmt.Errorf("%s: %w", ref.Path, err)
		}
		if err = add(Extension{Key: "skill/" + s.Name, Kind: "Skill", Name: s.Name, Description: s.Description, Roles: ref.Roles, Skill: &s, Path: ref.Path}); err != nil {
			return b, err
		}
	}
	for _, v := range p.Servers {
		if v.Roles == nil {
			v.Roles = p.Roles
		}
		if err := v.Validate(); err != nil {
			return b, err
		}
		if err := add(Extension{Key: "mcp/" + v.Name, Kind: "MCP", Name: v.Name, Description: strings.Join(v.Allow, ", "), Roles: v.Roles, Server: &v}); err != nil {
			return b, err
		}
	}
	return b, nil
}

func (c Config) Bundles() []Bundle {
	files := slices.Clone(c.Tools.ExtensionFiles)
	if _, err := os.Lstat(c.ExtensionPath(LocalTools)); !errors.Is(err, os.ErrNotExist) && !slices.Contains(files, LocalTools) {
		files = append(files, LocalTools)
	}
	var result []Bundle
	for _, file := range files {
		p, err := readPackage(c.ExtensionPath(file))
		b := Bundle{File: file}
		if err == nil {
			b, err = c.bundle(file, p, true)
		}
		if err == nil {
			err = conflict(result, b)
		}
		if err != nil {
			b.Entries = nil
			b.Problem = err.Error()
		}
		result = append(result, b)
	}
	return result
}

func conflict(all []Bundle, b Bundle) error {
	for _, prev := range all {
		if prev.Problem != "" {
			continue
		}
		if prev.ID == b.ID {
			return fmt.Errorf("已存在同名包 %s", b.ID)
		}
		for _, x := range prev.Entries {
			if x.Capability != nil || x.Problem != "" {
				continue
			}
			for _, y := range b.Entries {
				if x.Kind == y.Kind && x.Name == y.Name {
					return fmt.Errorf("%s 名称冲突 %s", x.Kind, x.Name)
				}
			}
		}
	}
	return nil
}

// Preview never launches an interpreter, script or MCP server.
func (c Config) Preview(file string) (Bundle, error) {
	p, err := readPackage(c.ExtensionPath(file))
	if err != nil {
		return Bundle{}, err
	}
	b, err := c.bundle(file, p, false)
	if err != nil {
		return b, err
	}
	if len(b.Entries) == 0 {
		return b, errors.New("清单没有工具")
	}
	return b, conflict(c.Bundles(), b)
}

func (c Config) SaveLocal(before, next Package) error {
	cur, err := c.LocalPackage()
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(cur, before) {
		return errors.New("本地工具已被修改，请重载")
	}
	b, err := c.bundle(LocalTools, next, true)
	if err != nil {
		return err
	}
	for _, e := range b.Entries {
		if e.Problem != "" && !slices.ContainsFunc(before.Skills, func(old SkillRef) bool { return old.Path == e.Path }) {
			return errors.New(e.Problem)
		}
	}
	others := slices.DeleteFunc(c.Bundles(), func(x Bundle) bool { return x.File == LocalTools })
	if err = conflict(others, b); err != nil {
		return err
	}
	return saveDocument(c.Root, "tools.local", next)
}
