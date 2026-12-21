package settings

import (
	"fmt"
	"strings"

	"github.com/Autumn-27/norma/skill"
)

// Guides are owned by a tool. They share the model's Skill name space but
// never become independent menu entries or independent enable switches.
func bindGuides(e *Extension, dir string, local bool, schema int) error {
	if e.Capability == nil && e.Server == nil {
		return nil
	}
	var path string
	if c := e.Capability; c != nil {
		path = c.Guide
		if schema == 2 && len(c.Commands)+len(c.Modules) != 1 {
			return fmt.Errorf("每条工具教学只能绑定一个命令或模块")
		}
	} else {
		path = e.Server.Guide
	}
	if path != "" {
		guide, err := readSkill(dir, path, local)
		if err != nil {
			return fmt.Errorf("教学 %s: %w", path, err)
		}
		e.Guide = &guide
	} else if schema == 2 && !local {
		return fmt.Errorf("缺少绑定的教学 SKILL.md")
	} else {
		// Existing manifests and manual additions without a custom guide.
		e.Guide = &skill.Skill{Name: strings.ReplaceAll(e.Key, "/", "-"), Description: e.Description}
		if c := e.Capability; c != nil {
			e.Guide.Instructions = c.Summary
			if len(c.Commands) > 0 {
				e.Guide.Instructions += "\n使用 bash 调用清单中的入口：" + strings.Join(c.Commands, "、") + "。先查本地帮助确认选项，用小样例检查退出码和输出，再处理输入。"
			}
			if len(c.Modules) > 0 {
				e.Guide.Instructions += "\n使用 " + c.Python + "，先验证 import " + strings.Join(c.Modules, ", ") + "。若无法导入，请核对解释器和模块名。"
			}
		} else {
			e.Guide.Instructions = "服务 " + e.Name + " 允许的方法：" + strings.Join(e.Server.Allow, "、") + "。先核对方法参数和必填字段，再按返回结果判断是否成功。"
		}
	}
	if e.Server != nil && len(e.Server.MethodGuides) > 0 {
		e.MethodGuides = make(map[string]skill.Skill, len(e.Server.Allow))
		for _, method := range e.Server.Allow {
			file := e.Server.MethodGuides[method]
			if file == "" {
				return fmt.Errorf("方法 %s 缺少教学", method)
			}
			g, err := readSkill(dir, file, local)
			if err != nil {
				return fmt.Errorf("方法 %s: %w", method, err)
			}
			e.MethodGuides[method] = g
		}
	}
	return nil
}

func checkNames(all []Bundle, next Bundle) error {
	seen := map[string]bool{}
	collect := func(b Bundle) error {
		for _, e := range b.Entries {
			if e.Problem != "" {
				continue
			}
			var names []string
			if e.Skill != nil {
				names = append(names, e.Skill.Name)
			}
			if e.Guide != nil {
				names = append(names, e.Guide.Name)
			}
			if e.Server != nil {
				names = append(names, "mcp/"+e.Server.Name)
			}
			for _, g := range e.MethodGuides {
				names = append(names, g.Name)
			}
			for _, n := range names {
				if seen[n] {
					return fmt.Errorf("Skill 或 MCP 名称冲突：%s", n)
				}
				seen[n] = true
			}
		}
		return nil
	}
	for _, b := range all {
		if b.Problem == "" {
			if err := collect(b); err != nil {
				return err
			}
		}
	}
	return collect(next)
}
