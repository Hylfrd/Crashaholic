package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/Autumn-27/artex/internal/toolmcp"
)

func (a *app) addTool() {
	types := []string{"工具包 · tools.toml", "CLI · 命令或可执行文件", "Python · 模块", "Skill · SKILL.md", "MCP · 外部工具服务"}
	switch a.prefs.category {
	case toolPacks:
		types = types[:1]
	case toolCLI:
		types = types[1:3]
	case toolSkills:
		types = types[3:4]
	case toolServers:
		types = types[4:]
	}
	a.showEdit(preference{label: "选择导入方式", options: types, value: types[0], submit: func(a *app, v string) error {
		kind, _, _ := strings.Cut(v, " ·")
		if kind == "工具包" {
			a.showEdit(preference{label: "导入清单", hint: "填写 tools.toml 路径，相对路径从 config 开始", submit: previewPackage})
			return nil
		}
		p, err := a.cfg.LocalPackage()
		if err != nil {
			return err
		}
		a.editTool(p, nil, kind)
		return nil
	}})
}

func previewPackage(a *app, path string) error {
	b, err := a.cfg.Preview(path)
	if err != nil {
		return err
	}
	rows := []string{"返回", strings.TrimSpace("导入 " + b.ID + " " + b.Version)}
	for _, e := range b.Entries {
		detail := e.Description
		if e.Capability != nil {
			detail = strings.Join(e.Capability.Commands, " ") + " " + e.Capability.Python + " " + strings.Join(e.Capability.Modules, " ")
		}
		if e.Server != nil {
			detail = e.Server.Command + " " + e.Server.URL + " · " + detail
		}
		rows = append(rows, e.Kind+"  "+e.Name+"   "+strings.Join(e.Roles, ",")+"   "+detail)
	}
	a.showEdit(preference{label: "预览 · 选「导入」保存，选择条目查看详情", value: rows[0], options: rows, submit: func(a *app, v string) error {
		if v == rows[0] {
			return nil
		}
		if v != rows[1] {
			return errors.New(v)
		}
		current, err := a.cfg.Preview(path)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, b) {
			return errors.New("清单已变化，请重新预览")
		}
		return a.saveTools(func(t *settings.Tools) { t.ExtensionFiles = append(t.ExtensionFiles, path) })
	}})
	return nil
}

type toolInput struct {
	label, hint string
	value       *string
}

func (a *app) editTool(p settings.Package, old *settings.Extension, kind string) {
	var id, detail, entry, args, token, exposure string
	roles := "triage,command,solver"
	python := "python3"
	if old != nil {
		roles = strings.Join(old.Roles, ",")
		id, detail, entry = old.Name, old.Description, old.Path
		if c := old.Capability; c != nil {
			entry = strings.Join(c.Commands, ",")
			if kind == "Python" {
				python = c.Python
				entry = strings.Join(c.Modules, ",")
			}
		}
		if s := old.Server; s != nil {
			token, exposure, entry = s.TokenEnv, s.Exposure, s.URL
			if s.Command != "" {
				entry = s.Command
			}
			if len(s.Args) > 0 {
				b, _ := json.Marshal(s.Args)
				args = string(b)
			}
		}
	}
	fields := []toolInput{{"名称", "字母、数字、短横线或下划线", &id}}
	switch kind {
	case "Skill":
		fields = []toolInput{{"SKILL.md 路径", "使用绝对路径。保留原文件，仅读取所选 Skill", &entry}}
	case "MCP":
		if exposure == "" {
			exposure = "deferred"
		}
		fields = append(fields, toolInput{"服务入口", "HTTPS / HTTP 地址或 stdio 程序名，参数在下一步填写", &entry},
			toolInput{"启动参数", "可选 JSON 字符串数组，例如 [\"mcp\"]，HTTP 服务留空", &args},
			toolInput{"允许的方法", "填写服务的原始方法名，用英文逗号分隔", &detail},
			toolInput{"令牌变量", "可选，填写环境变量名，不填写令牌本身", &token},
			toolInput{"展示方式", "deferred 按需查询，direct 直接展示", &exposure})
	default:
		label, hint := "命令", "可执行名或绝对路径，不带参数"
		if kind == "Python" {
			label, hint = "模块", "填写 import 使用的顶层名称，例如 PIL"
		}
		fields = append(fields, toolInput{label, hint, &entry}, toolInput{"用途", "简要描述何时使用此工具", &detail})
		if kind == "Python" {
			fields = append(fields, toolInput{"解释器", "使用 Python 3.11 以上的解释器名或绝对路径", &python})
		}
	}
	fields = append(fields, toolInput{"角色", "英文逗号分隔 main,triage,command,solver,writeup", &roles})
	var step func(int)
	step = func(i int) {
		f := fields[i]
		a.showEdit(preference{label: fmt.Sprintf("%s · %d/%d   %s", kind, i+1, len(fields), f.label), hint: f.hint, value: *f.value, submit: func(a *app, v string) error {
			if f.value != &args && f.value != &token && v == "" {
				return errors.New("此项不能为空")
			}
			if f.value == &args && v != "" {
				var check []string
				if json.Unmarshal([]byte(v), &check) != nil {
					return errors.New("参数必须是 JSON 字符串数组")
				}
			}
			*f.value = v
			if i+1 < len(fields) {
				step(i + 1)
				return nil
			}
			selected := splitList(roles)
			return a.saveToolRow(p, old, func(next *settings.Package) {
				switch kind {
				case "Skill":
					next.Skills = append(next.Skills, settings.SkillRef{Path: entry, Roles: selected})
				case "MCP":
					srv := toolmcp.Server{Name: id, TokenEnv: token, Exposure: exposure, Roles: selected, Allow: splitList(detail)}
					if strings.HasPrefix(entry, "http://") || strings.HasPrefix(entry, "https://") {
						srv.URL = entry
					} else {
						srv.Command = entry
					}
					if args != "" {
						_ = json.Unmarshal([]byte(args), &srv.Args)
					}
					next.Servers = append(next.Servers, srv)
				default:
					c := settings.Capability{ID: id, Summary: detail, Roles: selected}
					if kind == "Python" {
						c.Python = python
						c.Modules = splitList(entry)
					} else {
						c.Commands = []string{entry}
					}
					next.Capabilities = append(next.Capabilities, c)
				}
			})
		}})
	}
	step(0)
}

func splitList(s string) []string {
	items := strings.Split(s, ",")
	for i := range items {
		items[i] = strings.TrimSpace(items[i])
	}
	return items
}

func (a *app) saveToolRow(before settings.Package, old *settings.Extension, edit func(*settings.Package)) error {
	next := before
	next.Capabilities = slices.Clone(before.Capabilities)
	next.Skills = slices.Clone(before.Skills)
	next.Servers = slices.Clone(before.Servers)
	if old != nil {
		switch old.Kind {
		case "Skill":
			next.Skills = slices.DeleteFunc(next.Skills, func(v settings.SkillRef) bool { return v.Path == old.Path })
		case "MCP":
			next.Servers = slices.DeleteFunc(next.Servers, func(v toolmcp.Server) bool { return v.Name == old.Name })
		default:
			next.Capabilities = slices.DeleteFunc(next.Capabilities, func(v settings.Capability) bool { return v.ID == old.Name })
		}
	}
	if edit != nil {
		edit(&next)
	}
	if err := a.cfg.SaveLocal(before, next); err != nil {
		return err
	}
	a.prefs.tools = nil
	a.note = "本地工具列表已更新，重新打开项目后生效"
	return nil
}

type toolCheck struct {
	found map[string]settings.Availability
	note  string
}

func (a *app) checkTools(e *settings.Extension) {
	if e != nil && e.Disabled {
		a.note = "请先启用此条目"
		return
	}
	if e != nil && e.Skill != nil {
		a.showEdit(preference{label: "Skill 正文预览 · Esc 关闭", options: strings.Split(e.Skill.Instructions, "\n"), submit: func(*app, string) error { return nil }})
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	ch := make(chan toolCheck, 1)
	a.prefs.checking, a.prefs.cancel = ch, cancel
	a.note = "正在检查，Esc 取消"
	cfg := a.cfg
	go func() {
		defer cancel()
		if e != nil && e.Server != nil {
			ch <- toolCheck{note: checkMCP(ctx, *e.Server)}
			return
		}
		available := settings.CheckCapabilities(ctx, cfg.Bundles())
		var found, missing int
		for _, v := range available {
			found += len(v.Found)
			missing += len(v.Missing)
		}
		ch <- toolCheck{found: available, note: fmt.Sprintf("可见 %d 项，未找到 %d 项。仅检查命令和模块入口。", found, missing)}
	}()
}

func checkMCP(ctx context.Context, server toolmcp.Server) string {
	dir, err := os.MkdirTemp("", "ctf-mcp-check-")
	if err != nil {
		return err.Error()
	}
	defer os.RemoveAll(dir)
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err.Error()
	}
	tools, close, err := toolmcp.Open(ctx, server, path)
	if err != nil {
		return err.Error()
	}
	close()
	return fmt.Sprintf("已发现 %d 个允许的方法，未调用", len(tools))
}
