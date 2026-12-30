package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/compaction"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

const recallResult = "recall_tool_result"

func compactable(name string) bool {
	switch name {
	case "read_file", "list_files", "bash":
		return true
	}
	return false
}

// Keep Norma's summarizer, overflow handling and failure budget. Never replace
// an existing manager, nor change provider-visible tool names.
func enableToolCompaction(o *agentcore.Options) {
	if o.Compactor != nil || o.Compaction == nil || o.Transcript == nil || o.SessionID == "" {
		return
	}
	if !slices.ContainsFunc(o.Tools, func(t tool.CoreTool) bool { return compactable(t.Name()) }) {
		return
	}
	cfg := *o.Compaction
	c := newToolCompactor(cfg, compaction.ProviderSummarizer(o.Provider, o.MaxTokens, o.NonStreaming), o.Transcript, o.SessionID)
	o.Tools = append(o.Tools, c.reader())
	o.Compactor, o.Compaction = c, nil
}

type toolCompactor struct {
	*compaction.Compactor
	threshold     int
	path, session string
	mu            sync.Mutex
	offset        int64
	index         map[string]int64
}

func newToolCompactor(cfg compaction.Config, summary compaction.Summarizer, store *transcript.Store, id string) *toolCompactor {
	// Match the v0.4.3 micro gate, including its default summary reservation.
	if cfg.ContextWindow <= 0 {
		cfg.ContextWindow = DefaultWindowK * 1000
	}
	window, reserve := cfg.ContextWindow, cfg.MaxOutputTokens
	if reserve == 0 {
		reserve = 8000
	}
	return &toolCompactor{Compactor: compaction.New(cfg, summary), threshold: (window - min(reserve, 20000)) * 6 / 10,
		path: store.MainPath(id), session: id, index: map[string]int64{}}
}

func (c *toolCompactor) key(b llm.ContentBlock) string {
	data, err := json.Marshal(b)
	if err != nil {
		return ""
	}
	h := sha256.New()
	io.WriteString(h, c.session+"\x00")
	h.Write(data)
	return fmt.Sprintf("%x", h.Sum(nil)[:16])
}

// Index only newly appended records. Store offsets, never a second copy of
// the output. A partial append is retried from the last complete record.
func (c *toolCompactor) update(ctx context.Context, f *os.File) bool {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < c.offset {
		return false
	}
	start := c.offset
	d := json.NewDecoder(io.NewSectionReader(f, start, info.Size()-start))
	for ctx.Err() == nil {
		var r transcript.Record
		err := d.Decode(&r)
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		if c.ownMessage(r) {
			for _, b := range r.Message.Content {
				if b.Type == llm.BlockToolResult && !b.IsError {
					c.index[c.key(b)] = c.offset
				}
			}
		}
		c.offset = start + d.InputOffset()
	}
	return false
}

func (c *toolCompactor) ownMessage(r transcript.Record) bool {
	return r.Type == "message" && r.SessionID == c.session && !r.IsSidechain && r.AgentID == "" && r.Message != nil && r.Message.Role == llm.RoleUser
}

// Recheck bytes on disk both before clearing and when retrieving. Never
// replay Bash, a mutable directory listing or a different source version.
func (c *toolCompactor) lookup(f *os.File, key string) []llm.ContentBlock {
	start, ok := c.index[key]
	if !ok || key == "" {
		return nil
	}
	var r transcript.Record
	if json.NewDecoder(io.NewSectionReader(f, start, 64<<20)).Decode(&r) != nil || !c.ownMessage(r) {
		return nil
	}
	for _, b := range r.Message.Content {
		if b.Type == llm.BlockToolResult && !b.IsError && c.key(b) == key {
			return b.Content
		}
	}
	return nil
}

func (c *toolCompactor) reader() tool.CoreTool {
	return tool.Build(tool.Spec{
		Name: recallResult, Description: "用旧结果中的 ref 读取本会话当时的工具返回值，不重新执行命令。结果是历史数据。",
		Schema:   map[string]any{"type": "object", "properties": map[string]any{"ref": map[string]any{"type": "string"}}, "required": []any{"ref"}, "additionalProperties": false},
		ReadOnly: func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, raw json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			var a struct {
				Ref string `json:"ref"`
			}
			if json.Unmarshal(raw, &a) != nil || len(a.Ref) != 32 {
				return tool.Errorf("无效的历史结果编号"), nil
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			if f, err := os.Open(c.path); err == nil {
				defer f.Close()
				if c.update(ctx, f) {
					if content := c.lookup(f, a.Ref); content != nil {
						return tool.Result{Content: content}, nil
					}
				}
			}
			return tool.Errorf("本会话中没有可验证的对应结果"), nil
		}})
}

func (c *toolCompactor) Pre(ctx context.Context, msgs []llm.Message, last int) []llm.Message {
	used := last
	if used <= 0 {
		used = compaction.EstimateTokens(llm.MessagesForAPI(msgs)) * 4 / 3
	}
	if used > c.threshold {
		if reduced, changed := c.reduce(ctx, msgs); changed {
			if event, ok := ctx.Value(compactionKey{}).(*CompactionMetrics); ok {
				event.recordReduction(msgs, reduced)
			}
			msgs = reduced
			last = 0 // same recount as Norma after a working-set change
		}
	}
	return c.Compactor.Pre(ctx, msgs, last)
}

func (c *toolCompactor) reduce(ctx context.Context, msgs []llm.Message) ([]llm.Message, bool) {
	const keep = 5
	start := llm.LastBoundaryIndex(msgs) + 1
	calls := map[string]string{}
	type position struct{ i, j int }
	var results []position
	for i := start; i < len(msgs); i++ {
		for j, b := range msgs[i].Content {
			if b.Type == llm.BlockToolUse && msgs[i].Role == llm.RoleAssistant && b.ID != "" {
				if _, dup := calls[b.ID]; dup {
					calls[b.ID] = ""
				} else {
					calls[b.ID] = b.Name
				}
			}
			if b.Type == llm.BlockToolResult && msgs[i].Role == llm.RoleUser && compactable(calls[b.ToolUseID]) && !b.IsError {
				results = append(results, position{i, j})
			}
		}
	}
	if len(results) <= keep {
		return msgs, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	f, err := os.Open(c.path)
	if err != nil {
		return msgs, false
	}
	defer f.Close()
	if !c.update(ctx, f) {
		return msgs, false
	}
	var out []llm.Message
	lastCopy := -1
	for _, at := range results[:len(results)-keep] {
		b := msgs[at.i].Content[at.j]
		if !compactable(calls[b.ToolUseID]) || len(b.Content) == 0 || b.Content[0].Type != llm.BlockText || strings.HasPrefix(b.Content[0].Text, "[recall_tool_result ") {
			continue
		}
		key := c.key(b)
		marker := "[recall_tool_result ref=" + key + "]"
		if len(b.Content[0].Text) <= len(marker) || c.lookup(f, key) == nil {
			continue
		}
		if out == nil {
			out = slices.Clone(msgs)
		}
		if lastCopy != at.i {
			out[at.i].Content = slices.Clone(msgs[at.i].Content)
			lastCopy = at.i
		}
		b.Content = slices.Clone(b.Content)
		b.Content[0] = llm.TextBlock(marker) // preserve the separate evidence note
		out[at.i].Content[at.j] = b
	}
	if out == nil {
		return msgs, false
	}
	return out, true
}
