package settings

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Autumn-27/norma/skill"
	"github.com/Hylfrd/Crashaholic/internal/toolmcp"
	"gopkg.in/yaml.v3"
)

type Tools struct {
	ShellTimeout int               `toml:"shell_timeout_seconds"`
	ReadMax      int64             `toml:"read_bytes"`
	WriteMax     int64             `toml:"write_bytes"`
	Environment  map[string]string `toml:"environment,omitempty"`
	List         []Tool            `toml:"tool,omitempty"`
	Manuals      []string          `toml:"manuals,omitempty"`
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

// A named executable uses the VM's PATH unless the operator supplied a path.
var RuntimeCommands = []string{
	"shell", "python3", "java", "node", "go", "gcc", "g++", "rustc", "dotnet",
	"zsh", "pwsh", "ruby", "php", "perl", "lua", "deno", "bun",
	"pip3", "uv", "npm", "pnpm", "yarn", "cargo",
	"javac", "mvn", "gradle", "clang", "clang++", "make", "cmake", "ninja", "git", "sqlite3",
}

func (t Tools) Command(name string) string {
	if path := t.Environment[name]; path != "" {
		return path
	}
	if name == "shell" {
		// Avoid scanning the entire WSL/Windows PATH for optional shells on
		// every turn. Only the interactive picker needs the full list.
		for _, candidate := range shellNames {
			if path, err := exec.LookPath(t.Command(candidate)); err == nil && filepath.IsAbs(path) {
				return path
			}
		}
		return "bash"
	}
	return name
}

var shellNames = []string{"bash", "sh", "zsh", "fish", "dash", "ksh", "mksh", "ash", "tcsh", "nu", "pwsh", "powershell"}

// Prefer Bash for existing projects. Discovery only inspects PATH and
// configured executables; it never executes shell startup files.
func (t Tools) DetectShells() []string {
	var paths []string
	for _, name := range shellNames {
		if path, err := exec.LookPath(t.Command(name)); err == nil && filepath.IsAbs(path) && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths
}

func (t Tools) Interpreter(v Tool) string {
	if v.Python != "" {
		return v.Python
	}
	return t.Command("python3")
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
	known := map[string]bool{}
	for _, key := range RuntimeCommands {
		known[key] = true
	}
	for key, path := range t.Environment {
		if !known[key] || !validCommand(path) {
			return fmt.Errorf("无效的全局环境路径：%s", key)
		}
	}
	seen := map[string]bool{}
	for _, v := range t.List {
		if err := v.Validate(); err != nil {
			return fmt.Errorf("%s: %w", v.Name, err)
		}
		k := strings.ToLower(v.Name)
		if seen[k] {
			return fmt.Errorf("工具名称重复：%s", v.Name)
		}
		seen[k] = true
	}
	return nil
}

// A missing guide can be repaired without making unrelated registrations unusable.
func (c Config) CheckGuide(file string, toolIndex, manualIndex int) error {
	if file == "" {
		return nil
	}
	s, err := c.ReadGuide(file)
	if err != nil {
		return err
	}
	conflict := func(other string) bool {
		if other == "" {
			return false
		}
		g, err := c.ReadGuide(other)
		return err == nil && g.Name == s.Name
	}
	for i, v := range c.Tools.List {
		if i != toolIndex && conflict(v.Guide) {
			return fmt.Errorf("Skill %s 已绑定 %s", s.Name, v.Name)
		}
	}
	for i, path := range c.Tools.Manuals {
		if i != manualIndex && conflict(path) {
			return fmt.Errorf("通用 Skill 已存在：%s", s.Name)
		}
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

// Use explicit interpreter paths in tool hints and expose the same runtime
// directories to child processes, without changing the supervisor's PATH.
func (t Tools) ShellEnv() []string {
	var dirs, env []string
	for _, name := range RuntimeCommands {
		path := t.Environment[name]
		if path == "" {
			continue
		}
		key := strings.ToUpper(name)
		switch name {
		case "python3":
			key = "PYTHON"
		case "g++":
			key = "CXX"
		case "gcc":
			key = "CC"
		case "clang++":
			key = "CLANGXX"
		}
		env = append(env, "CTF_"+key+"="+path)
		if filepath.IsAbs(path) {
			dir := filepath.Dir(path)
			if !slices.Contains(dirs, dir) {
				dirs = append(dirs, dir)
			}
		}
	}
	if len(dirs) > 0 {
		env = append(env, "PATH="+strings.Join(append(dirs, os.Getenv("PATH")), string(os.PathListSeparator)))
	}
	return env
}

func LoadTools(root string) (Tools, error) {
	t := Tools{ShellTimeout: 120, ReadMax: 65536, WriteMax: 1048576}
	if err := loadFile(filepath.Join(root, "config", "tools.toml"), &t); err != nil {
		return Tools{}, err
	}
	return t, t.validate()
}
