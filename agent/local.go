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

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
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
	Emit                   func(kind, detail string)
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
	return runLocal(ctx, cfg, req, provider)
}

// runLocal also accepts an in-process provider for deterministic session tests.
func runLocal(ctx context.Context, cfg Config, req LocalTurn, provider llm.Provider) (string, error) {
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
	opts := agentcore.Options{
		Provider:     budgetProvider(ctx, meterProvider(ctx, provider)),
		SystemPrompt: []string{req.Prompt},
		// A nil list makes norma inject its built-in tools (including shell).
		// Only project-supplied callbacks and local research helpers may run.
		Tools:                  append([]actool.CoreTool{}, req.Tools...),
		DisableBackgroundTasks: true,
		PermissionMode:         permission.ModeBypass,
		MaxConcurrency:         1,
		WorkingDir:             req.WorkDir,
		ToolOutputDir:          filepath.Join(req.WorkDir, "cmd-output"),
		Transcript:             store,
		SessionID:              req.ID,
		Compaction:             compactionConfig(cfg.CompactionWindow()),
		MaxTurns:               req.MaxTurns,
		MaxDuration:            req.MaxDuration,
		MaxTokens:              cfg.MaxTokens,
		NonStreaming:           !cfg.Stream,
	}
	enableNoa(&opts, func() bool { return req.Noa }, req.TranscriptDir, req.ID, noaWarn(req.ID))
	if req.Role != "main" {
		ctx = withoutResearchGuide(WithResearchOptimization(ctx, true))
		if err := AttachResearchRuntime(ctx, &opts, cfg.Model, req.WorkDir, req.Message); err != nil {
			return "", err
		}
	}
	research, err := attachCTFResearch(ctx, &opts, req.Role, req.Message, req.MaxTurns)
	if err != nil {
		return "", err
	}
	return runSession(ctx, opts, req.Role, req.Message, research, req.progress)
}

// Keep raw tool arguments, file contents and hidden reasoning out of the
// shared activity feed. Detailed tool records belong to the private session.
func (r LocalTurn) progress(a db.Activity) {
	if r.Emit == nil {
		return
	}
	switch a.Kind {
	case "tool_use", "tool_result":
		r.Emit(a.Kind, a.Tool)
	case "usage":
		b, _ := json.Marshal(map[string]*int{
			"input_tokens": a.InputTokens, "output_tokens": a.OutputTokens,
			"cache_read_tokens": a.CacheReadTokens, "cache_write_tokens": a.CacheWriteTokens,
		})
		r.Emit(a.Kind, string(b))
	case "text", "result":
		r.Emit(a.Kind, RedactResearchText(a.Detail))
	}
}
