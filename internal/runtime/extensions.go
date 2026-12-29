package runtime

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"time"

	"github.com/Autumn-27/norma/skill"
	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func (r *Runtime) attachExtensions(ctx context.Context, s project.Session, turn *agent.LocalTurn, key string) func() {
	if s.Role == "main" {
		return func() {}
	}
	var cleanup []func()
	previous := r.takeIdleMCP(s.ID)
	defer previous.stop()
	retained := make(sessionExtensions)
	reg := skill.NewRegistry()
	var hints []string
	var deferred []tool.CoreTool
	cfg := r.Config
	// A managed project stays open across terminal sessions. Take one
	// consistent snapshot of tool paths and registrations for the whole turn.
	if r.managed {
		fresh, err := settings.LoadTools(cfg.Root)
		if err != nil {
			r.mainEvent("tool_unavailable", s, err.Error())
			cfg.Tools.List = nil
			cfg.Tools.Manuals = nil
		} else {
			cfg.Tools = fresh
		}
	}
	turn.Tools = append(turn.Tools, r.jobTools(s, cfg.Tools)...)
	names := map[string]bool{}
	for _, t := range turn.Tools {
		names[t.Name()] = true
	}
	for _, file := range cfg.Tools.Manuals {
		if g, err := cfg.ReadGuide(file); err == nil {
			reg.Add(g)
		} else {
			r.mainEvent("tool_unavailable", s, err.Error())
		}
	}
	manuals := reg.Tool().Prompt()
	for _, v := range cfg.Tools.List {
		if err := v.Validate(); err != nil {
			r.mainEvent("tool_unavailable", s, v.Name+" · "+err.Error())
			continue
		}
		var entry string
		switch v.Kind {
		case "CLI":
			if runtime.GOOS != "linux" {
				continue
			}
			paths := []string{cfg.Tools.Command(v.Path)}
			for _, path := range v.Members {
				paths = append(paths, cfg.Tools.Command(path))
			}
			entry = strings.Join(paths, ", ")
		case "Python":
			if runtime.GOOS != "linux" {
				continue
			}
			entry = cfg.Tools.Interpreter(v) + " · import " + v.Path
		case "MCP":
			server := v.Server()
			if server.Command != "" {
				server.Command = cfg.Tools.Command(server.Command)
			}
			endpoints, close, err := r.openExtension(ctx, s, server, v.Lifetime, previous, retained)
			if err != nil {
				r.mainEvent("tool_unavailable", s, v.Name+" · "+err.Error())
				continue
			}
			if close != nil {
				cleanup = append(cleanup, close)
			}
			entry = "MCP: " + v.Name
			for _, t := range endpoints {
				if names[t.Name()] {
					r.mainEvent("tool_unavailable", s, "重复工具名 "+t.Name())
					continue
				}
				names[t.Name()] = true
				observed := &externalTool{CoreTool: t, record: func(method string, ok bool, elapsed time.Duration) {
					r.mainEvent("tool_mcp", s, marshal(map[string]any{"name": method, "ok": ok, "elapsed_ms": elapsed.Milliseconds()}))
				}}
				if server.Exposure == "direct" {
					turn.Tools = append(turn.Tools, observed)
				} else {
					deferred = append(deferred, observed)
				}
			}
		}
		hint := v.Name + " · " + entry
		summary := v.Summary
		if v.Guide != "" {
			g, err := cfg.ReadGuide(v.Guide)
			if err != nil {
				r.mainEvent("tool_unavailable", s, v.Name+" · "+err.Error())
			} else if _, exists := reg.Get(g.Name); exists {
				r.mainEvent("tool_unavailable", s, "重复 Skill "+g.Name)
			} else {
				// Keep a guide portable when the VM interpreter or wrapper changes.
				g.Instructions = strings.NewReplacer(
					"{{entry}}", cfg.Tools.Command(v.Path),
					"{{python}}", cfg.Tools.Interpreter(v),
				).Replace(g.Instructions)
				reg.Add(g)
				hint += " · Skill=" + g.Name
				if summary == "" {
					summary = g.Description
				}
			}
		}
		if summary != "" {
			hint += " · " + summary
		}
		hints = append(hints, hint)
	}
	if runtime.GOOS == "linux" && len(cfg.Tools.Environment) > 0 {
		var paths []string
		for _, name := range settings.RuntimeCommands {
			if path := cfg.Tools.Environment[name]; path != "" {
				paths = append(paths, name+"="+path)
			}
		}
		turn.Prompt += "\n全局环境入口：" + strings.Join(paths, "，")
	}
	if len(hints) > 0 {
		turn.Prompt += "\n已登记的工具（通过 bash 工具调用所选 Shell 执行命令和 Python；标注 Skill 时可按名称读取操作说明）：\n" + strings.Join(hints, "\n")
	}
	if len(reg.List()) > 0 {
		turn.Tools = append(turn.Tools, catalogSkill{reg.Tool(), manuals})
	}
	attachDeferred(turn, deferred)
	return func() {
		r.parkMCP(ctx, s, retained, 10*time.Minute)
		for _, close := range cleanup {
			close()
		}
	}
}

func attachDeferred(turn *agent.LocalTurn, deferred []tool.CoreTool) {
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
