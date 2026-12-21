package runtime

import (
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Autumn-27/artex/agent"
)

// Ephemeral, scoped to one active turn. No tool inputs, results or reasoning
// blocks are collected. The durable final reply replaces this view.
type livePreview struct {
	mu          sync.Mutex
	id, started int64
	text        []byte
	tool        string
}

func (p *livePreview) observe(kind, detail string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch kind {
	case "visible_delta":
		p.tool = ""
		p.text = append(p.text, detail...)
		if len(p.text) > 16384 {
			tail := p.text[len(p.text)-12288:]
			for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
				tail = tail[1:]
			}
			p.text = append([]byte("…"), tail...)
		}
	case "tool_use":
		p.text = p.text[:0]
		p.tool = detail
	case "tool_result":
		if p.tool == detail {
			p.tool = ""
		}
	}
}

func (r *Runtime) Preview(id string) (turnID, startedMS int64, text, tool string) {
	r.mu.Lock()
	p := r.active[id].preview
	r.mu.Unlock()
	if p == nil {
		return
	}
	p.mu.Lock()
	text, tool = string(p.text), p.tool
	p.mu.Unlock()
	return p.id, p.started, agent.RedactResearchText(strings.ToValidUTF8(text, "")), tool
}
