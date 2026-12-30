package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	Inbox                  *TurnInbox
	OnTool                 func(ToolActivity)
	Emit                   func(kind, detail string)
}

// CallID is an opaque, turn-local correlation key. The TUI-only Instruction
// and Result fields carry bounded tool parameters and returns; public
// activity events never include them.
type ToolActivity struct {
	CallID, Name, Status string
	Instruction, Result  string
}

// RunLocal keeps the model history separate from the session's private files.
// Tool callbacks publish durable results directly, independently of the
// optional progress stream and of whether a later model request succeeds.
func RunLocal(ctx context.Context, cfg Config, req LocalTurn) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if cfg.Vision {
		cfg.toolImages = &turnImages{}
		ctx = context.WithValue(ctx, turnImagesKey{}, cfg.toolImages)
	}
	provider, err := cfg.NewProvider()
	if err != nil {
		return "", err
	}
	if !ValidProjectRole(req.Role) {
		return "", errors.New("unknown project session role")
	}
	if !strings.HasPrefix(req.ID, req.Role+"-") || len(req.ID) == len(req.Role)+1 ||
		strings.ContainsAny(req.ID, "/\\:\x00") || !filepath.IsLocal(req.ID) {
		return "", errors.New("invalid project session ID")
	}
	if req.WorkDir == "" || req.TranscriptDir == "" {
		return "", errors.New("missing session directories")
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
		// Only project-supplied tools may run.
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
		MaxTokens:      cfg.MaxTokens,
		NonStreaming:   !cfg.Stream,
	}
	enableToolCompaction(&opts)
	observeCompaction(ctx, &opts)
	if mail != nil {
		for i, t := range opts.Tools {
			opts.Tools[i] = &mailTool{CoreTool: t, mail: mail}
		}
	}
	return runSession(ctx, opts, req.Message, req.progress)
}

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
		r.OnTool(ToolActivity{
			CallID: a.CallID, Name: a.Tool, Status: status,
			Instruction: a.Instruction, Result: a.Result,
		})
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
		r.Emit(a.Kind, a.Detail)
	}
}
