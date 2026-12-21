package runtime

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/settings"
	"github.com/Autumn-27/artex/internal/toolmcp"
	"github.com/Autumn-27/norma/skill"
	"github.com/Autumn-27/norma/tool"
)

// This snapshot belongs to the open project, not to a model or a resumed transcript.
type extensions struct {
	packs        []settings.Bundle
	availability map[string]settings.Availability
}

func (r *Runtime) attachExtensions(ctx context.Context, s project.Session, turn *agent.LocalTurn, key string) func() {
	var cleanup []func()
	reg := skill.NewRegistry()
	var guides []skill.Skill
	var services []string
	var deferred []tool.CoreTool
	var hints []string
	hasShell := slices.ContainsFunc(turn.Tools, func(t tool.CoreTool) bool { return t.Name() == "bash" })
	names := map[string]bool{}
	for _, t := range turn.Tools {
		names[t.Name()] = true
	}
	if s.Role == "main" {
		added, close := r.projectTools(ctx, s, turn, key, names)
		deferred = append(deferred, added...)
		if close != nil {
			cleanup = append(cleanup, close)
		}
	}
	for _, p := range r.ext.packs {
		for _, e := range p.Entries {
			if e.Disabled || e.Problem != "" {
				continue
			}
			switch {
			case e.Skill != nil:
				reg.Add(*e.Skill)
			case e.Capability != nil && hasShell:
				if f := r.ext.availability[e.Key].Found; len(f) > 0 {
					hints = append(hints, e.Guide.Name+" · "+e.Description+" ("+strings.Join(f, ", ")+")")
					guides = append(guides, *e.Guide)
				}
			case e.Server != nil:
				endpoints, close, err := toolmcp.Open(ctx, *e.Server, s.WorkDir)
				if err != nil {
					r.mainEvent("tool_unavailable", s, e.Name+" · "+err.Error())
					continue
				}
				cleanup = append(cleanup, close)
				var bindings []string
				for i, t := range endpoints {
					if names[t.Name()] {
						r.mainEvent("tool_unavailable", s, "重复工具名 "+t.Name())
						continue
					}
					names[t.Name()] = true
					if g, ok := e.MethodGuides[e.Server.Allow[i]]; ok {
						guides = append(guides, g)
						bindings = append(bindings, e.Server.Allow[i]+"="+g.Name)
					}
					observed := &externalTool{CoreTool: t, record: func(method string, ok bool, elapsed time.Duration) {
						r.mainEvent("tool_mcp", s, marshal(map[string]any{"name": method, "ok": ok, "elapsed_ms": elapsed.Milliseconds()}))
					}}
					if e.Server.Exposure == "direct" {
						turn.Tools = append(turn.Tools, observed)
					} else {
						deferred = append(deferred, observed)
					}
				}
				guides = append(guides, *e.Guide)
				services = append(services, e.Name+" → "+e.Guide.Name+"  "+strings.Join(bindings, ", "))
			}
		}
	}
	if len(guides) > 0 {
		turn.Prompt += "\n工具教学：遇到匹配的工具时，用 Skill 的 name 加载对应教学，再按实际入口和参数调用。同一会话已加载的教学可复用。"
	}
	if len(hints) > 0 {
		turn.Prompt += "\n当前 Linux 环境可从 bash 使用的命令和模块（按需选用）：\n" + strings.Join(hints, "\n")
	}
	if len(services) > 0 {
		turn.Prompt += "\nMCP 服务 → 教学（方法=教学）：\n" + strings.Join(services, "\n")
	}
	if len(reg.List()) > 0 || len(guides) > 0 {
		// Keep the independent manuals in the SDK listing. The tool catalog
		// above already advertises guides; don't displace manuals or repeat them.
		manuals := reg.Tool().Prompt()
		for _, g := range guides {
			reg.Add(g)
		}
		turn.Tools = append(turn.Tools, catalogSkill{reg.Tool(), manuals})
	}
	if len(deferred) > 0 {
		// A separate registry prevents direct calls to hidden names. The SDK's
		// DeferredTools option alone only removes their provider schemas.
		extra := tool.NewRegistry(deferred...)
		ids := make([]string, 0, len(deferred))
		for _, t := range deferred {
			ids = append(ids, t.Name())
		}
		turn.Prompt += "\n" + tool.RenderDeferredToolsBlock(ids)
		turn.Tools = append(turn.Tools, tool.NewSearchExtraTools(extra, ids), tool.NewExecuteExtraTool(extra, tool.NewUnlockSet(ids...)))
	}
	return func() {
		for _, close := range cleanup {
			close()
		}
	}
}

type catalogSkill struct {
	tool.CoreTool
	manuals string
}

func (s catalogSkill) Prompt() string {
	return s.manuals + "\n工具教学的 name 见本轮工具目录。"
}

type externalTool struct {
	tool.CoreTool
	record func(string, bool, time.Duration)
}

func (t *externalTool) Call(ctx context.Context, in json.RawMessage, tc *tool.ToolContext) (tool.Result, error) {
	start := time.Now()
	result, err := t.CoreTool.Call(ctx, in, tc)
	t.record(t.Name(), err == nil && !result.IsError, time.Since(start))
	return result, err
}
