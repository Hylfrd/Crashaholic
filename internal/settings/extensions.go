package settings

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Autumn-27/norma/skill"
	"github.com/Hylfrd/Crashaholic/internal/environment"
	"github.com/Hylfrd/Crashaholic/internal/toolmcp"
	"gopkg.in/yaml.v3"
)

type Tools struct {
	ShellTimeout int                  `toml:"shell_timeout_seconds"`
	ReadMax      int64                `toml:"read_bytes"`
	WriteMax     int64                `toml:"write_bytes"`
	RuntimePath  string               `toml:"runtime,omitempty"`
	List         []Tool               `toml:"tool,omitempty"`
	Manuals      []string             `toml:"manuals,omitempty"`
	Runtime      *environment.Runtime `toml:"-"`
}

// A logical tool is one row. Members are additional CLI entry points,
// not separate registrations. Guide is optional for every kind.
type Tool struct {
	Kind     string   `toml:"kind"`
	Name     string   `toml:"name"`
	Path     string   `toml:"path"`
	Summary  string   `toml:"summary,omitempty"`
	Guide    string   `toml:"guide,omitempty"`
	Python   string   `toml:"python,omitempty"`
	Members  []string `toml:"members,omitempty"`
	Args     []string `toml:"args,omitempty"`
	Allow    []string `toml:"allow,omitempty"`
	TokenEnv string   `toml:"token_env,omitempty"`
	Exposure string   `toml:"exposure,omitempty"`
	Lifetime string   `toml:"lifetime,omitempty"`
}

func (c Config) GuidePath(file string) string {
	if filepath.IsAbs(file) {
		return file
	}
	return filepath.Join(c.Root, "config", file)
}

var validID = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
var moduleID = regexp.MustCompile("^[A-Za-z_][A-Za-z_0-9]*$")

// Command returns the manifest-resolved value for a fixed runtime entry.
// Ordinary names stay as names and are resolved by the child PATH inside the
// configured environment, never by a host LookPath call.
func (t Tools) Command(name string) string {
	if t.Runtime == nil {
		return name
	}
	return t.Runtime.Resolve(name)
}

func (t Tools) Interpreter(v Tool) string {
	if v.Python != "" {
		return v.Python
	}
	if t.Runtime != nil {
		return t.Runtime.Python
	}
	return ""
}

func (v Tool) Server() toolmcp.Server {
	s := toolmcp.Server{Name: v.Name, Args: v.Args, TokenEnv: v.TokenEnv, Allow: v.Allow, Exposure: v.Exposure}
	if strings.HasPrefix(v.Path, "http://") || strings.HasPrefix(v.Path, "https://") {
		s.URL = v.Path
	} else {
		s.Command = v.Path
	}
	return s
}

func validCommand(name string) bool {
	return strings.TrimSpace(name) != "" && !strings.ContainsAny(name, "\r\n\x00") && (filepath.IsAbs(name) || filepath.Base(name) == name && name != "." && name != "..")
}

func (v Tool) Validate() error {
	if strings.TrimSpace(v.Name) == "" || len(v.Name) > 128 || strings.ContainsAny(v.Name+v.Summary, "\r\n\x00") || len(v.Summary) > 1024 {
		return errors.New("请填写有效的工具名和单行用途")
	}
	if v.Kind != "MCP" && (len(v.Args)+len(v.Allow) > 0 || v.TokenEnv != "" || v.Exposure != "" || v.Lifetime != "") {
		return errors.New("只有 MCP 可以指定服务参数")
	}
	if v.Kind != "CLI" && len(v.Members) > 0 || v.Kind != "Python" && v.Python != "" {
		return errors.New("工具类型与入口不匹配")
	}
	switch v.Kind {
	case "CLI":
		seen := map[string]bool{}
		for _, path := range append([]string{v.Path}, v.Members...) {
			if !validCommand(path) || seen[path] {
				return errors.New("请输入不重复的命令名或绝对路径")
			}
			seen[path] = true
		}
	case "Python":
		if !moduleID.MatchString(v.Path) || v.Python != "" && !validCommand(v.Python) {
			return errors.New("请指定 Python 顶层模块名及有效解释器")
		}
	case "MCP":
		server := v.Server()
		if v.Lifetime != "" && v.Lifetime != "turn" && v.Lifetime != "session" {
			return errors.New("MCP 生命周期须为 turn 或 session")
		}
		if v.Lifetime == "session" && server.Command == "" {
			return errors.New("仅本地 stdio MCP 可按会话复用")
		}
		return server.Validate()
	default:
		return errors.New("工具类型必须是 CLI、Python 或 MCP")
	}
	return nil
}

func (t Tools) validate() error {
	seen := map[string]bool{}
	for _, v := range t.List {
		if err := v.Validate(); err != nil {
			return fmt.Errorf("%s: %w", v.Name, err)
		}
		if t.Runtime != nil {
			check := func(entry string) error {
				return t.Runtime.ValidateCommand(entry)
			}
			switch v.Kind {
			case "CLI":
				for _, entry := range append([]string{v.Path}, v.Members...) {
					if err := check(entry); err != nil {
						return fmt.Errorf("%s: %w", v.Name, err)
					}
				}
			case "MCP":
				if v.Path != "" && !strings.HasPrefix(v.Path, "http://") && !strings.HasPrefix(v.Path, "https://") {
					if err := check(v.Path); err != nil {
						return fmt.Errorf("%s: %w", v.Name, err)
					}
				}
			case "Python":
				if v.Python != "" {
					if err := check(v.Python); err != nil {
						return fmt.Errorf("%s: %w", v.Name, err)
					}
				}
			}
		}
		k := strings.ToLower(v.Name)
		if seen[k] {
			return fmt.Errorf("工具名称重复：%s", v.Name)
		}
		seen[k] = true
	}
	return nil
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

func (c Config) ReadGuide(file string) (skill.Skill, error) {
	var s skill.Skill
	if filepath.Base(file) != "SKILL.md" {
		return s, errors.New("请选择 SKILL.md")
	}
	var f *os.File
	var err error
	dir := filepath.Join(c.Root, "config")
	if filepath.IsAbs(file) {
		f, err = os.Open(file)
	} else {
		if !filepath.IsLocal(file) {
			return s, errors.New("Skill 使用绝对路径或 config 内的相对路径")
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
	s.Dir = filepath.Dir(c.GuidePath(file))
	s.MCPs = nil
	return s, nil
}

func LoadTools(root string) (Tools, error) {
	t := Tools{ShellTimeout: 120, ReadMax: 65536, WriteMax: 1048576}
	if err := loadFile(filepath.Join(root, "config", "tools.toml"), &t); err != nil {
		return Tools{}, err
	}
	if strings.TrimSpace(t.RuntimePath) != "" {
		runtime, err := environment.Load(root, t.RuntimePath)
		if err != nil {
			return Tools{}, err
		}
		t.Runtime = runtime
	}
	return t, t.validate()
}
