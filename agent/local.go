package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

// LocalTurn describes one turn of a project session. The project owner
// serializes turns for each ID and supplies the tools allowed in that workspace.
type LocalTurn struct {
	ID, Role               string
	WorkDir, TranscriptDir string
	Prompt, Message        string
	Tools                  []actool.CoreTool
	MaxTurns               int
	MaxDuration            time.Duration
	Noa                    bool
	Inbox                  *TurnInbox
	CanWait                func() bool
	PreserveObjective      bool
	OnHandoff              func(string)
	OnTool                 func(ToolActivity)
	Emit                   func(kind, detail string)
}

// CallID is an opaque, turn-local correlation key. Never display or persist
// it, tool arguments, result text, or private reasoning in activity records.
type ToolActivity struct {
	CallID, Name, Status, Summary, Execution string
	TextBytes                                int
}

// RunLocal keeps the model history separate from the session's private files.
// Tool callbacks publish durable results directly, independently of the
// optional progress stream and of whether a later model request succeeds.
func RunLocal(ctx context.Context, cfg Config, req LocalTurn) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	provider, err := cfg.NewProvider()
	if err != nil {
		return "", err
	}
	if req.Role != "main" && req.Role != "writeup" && !RequiresResearchMemory(req.Role) {
		return "", errors.New("unknown project session role")
	}
	if !strings.HasPrefix(req.ID, req.Role+"-") || len(req.ID) == len(req.Role)+1 ||
		strings.ContainsAny(req.ID, "/\\:\x00") || !filepath.IsLocal(req.ID) {
		return "", errors.New("invalid project session ID")
	}
	if req.WorkDir == "" || req.TranscriptDir == "" {
		return "", errors.New("missing session directories")
	}
	if req.MaxDuration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.MaxDuration)
		defer cancel()
	}
	for _, dir := range []string{req.TranscriptDir, req.WorkDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
	}
	store := transcript.NewStore(req.TranscriptDir)
	// The SDK writes asynchronously with respect to the agent's actions. Check
	// writability before accepting a prompt or invoking any project tools.
	path := store.MainPath(req.ID)
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return "", &SessionResumeError{SessionID: req.ID, Cause: errors.New("invalid transcript file")}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return "", fmt.Errorf("open project transcript: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	mail := newLiveMail(req.Inbox)
	opts := agentcore.Options{
		Provider:     meterProvider(ctx, provider, mail),
		SystemPrompt: []string{req.Prompt},
		// A nil list makes norma inject its built-in tools (including shell).
		// Only project-supplied callbacks and local research helpers may run.
		Tools:                  append([]actool.CoreTool{}, req.Tools...),
		DisableBackgroundTasks: true,
		PermissionMode:         permission.ModeBypass,
		// Norma serializes tools unless they explicitly declare concurrency safety.
		MaxConcurrency: 4,
		WorkingDir:     req.WorkDir,
		ToolOutputDir:  filepath.Join(req.WorkDir, "cmd-output"),
		Transcript:     store,
		SessionID:      req.ID,
		Compaction:     compactionConfig(cfg.CompactionWindow()),
		MaxTurns:       req.MaxTurns,
		MaxDuration:    req.MaxDuration,
		MaxTokens:      cfg.MaxTokens,
		NonStreaming:   !cfg.Stream,
	}
	enableNoa(&opts, func() bool { return req.Noa }, req.TranscriptDir, req.ID, noaWarn(req.ID))
	if req.Role != "main" {
		ctx = withoutResearchGuide(WithResearchOptimization(ctx, true))
		if err := AttachResearchRuntime(ctx, &opts, cfg.Model, req.WorkDir, req.Message); err != nil {
			return "", err
		}
	}
	seed := req.Message
	if req.PreserveObjective {
		seed = ""
	}
	research, err := attachCTFResearch(ctx, &opts, req.Role, seed, req.MaxTurns)
	if err != nil {
		return "", err
	}
	enableToolCompaction(&opts)
	if research != nil {
		research.canWait = req.CanWait
		research.preserveObjective = req.PreserveObjective
	}
	if mail != nil {
		for i, t := range opts.Tools {
			opts.Tools[i] = &mailTool{CoreTool: t, mail: mail}
		}
	}
	// Do not take arbitrary model-provided names into the activity stream.
	// Deferred MCP aliases are supplied separately in the host tool catalog.
	names := make(map[string]bool, len(opts.Tools))
	for _, t := range opts.Tools {
		names[t.Name()] = true
	}
	text, err := runSession(ctx, opts, req.Message, research, func(a activity) {
		if a.Tool != "" && !names[a.Tool] && !(strings.HasPrefix(a.Tool, "mcp__") && strings.Contains(req.Prompt, "\n"+a.Tool+"\n")) {
			a.Tool = "unknown_tool"
			a.Public, a.Execution = "", ""
		}
		if cfg.APIKey != "" && strings.Contains(a.Execution, cfg.APIKey) {
			a.Execution = ""
		}
		req.progress(a)
	})
	if research != nil && req.OnHandoff != nil {
		research.mu.Lock()
		status, detail := research.state.Status, research.handoff
		research.mu.Unlock()
		if detail != "" && (status == "completed" || status == "blocked") {
			req.OnHandoff(detail)
		}
	}
	return text, err
}

// Keep raw tool arguments, file contents and hidden reasoning out of the
// shared activity feed. Detailed tool records belong to the private session.
func (r LocalTurn) progress(a activity) {
	if r.OnTool != nil && (a.Kind == "tool_use" || a.Kind == "tool_result") {
		status := "running"
		if a.Kind == "tool_result" {
			switch {
			case a.Interrupted:
				status = "interrupted"
			case a.IsError:
				status = "failed"
			default:
				status = "completed"
			}
		}
		r.OnTool(ToolActivity{CallID: a.CallID, Name: a.Tool, Status: status, TextBytes: a.TextBytes, Summary: a.Public, Execution: a.Execution})
		return
	}
	if r.Emit == nil {
		return
	}
	switch a.Kind {
	case "visible_delta":
		r.Emit(a.Kind, a.Detail)
	case "tool_use", "tool_result":
		r.Emit(a.Kind, a.Tool)
	case "usage":
		if a.Usage == nil {
			return
		}
		b, _ := json.Marshal(map[string]int{
			"input_tokens": a.Usage.InputTokens, "output_tokens": a.Usage.OutputTokens,
			"cache_read_tokens": a.Usage.CacheReadTokens, "cache_write_tokens": a.Usage.CacheWriteTokens,
		})
		r.Emit(a.Kind, string(b))
	case "text", "result":
		r.Emit(a.Kind, RedactResearchText(a.Detail))
	}
}
