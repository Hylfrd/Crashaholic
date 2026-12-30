package agent

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
)

// WireUsage retains only counters. A pointer distinguishes reported zero from
// an absent field, which the SDK's normalized Usage cannot represent.
type WireUsage struct {
	Cached    *int `json:"cached_tokens,omitempty"`
	Hit       *int `json:"prompt_cache_hit_tokens,omitempty"`
	Miss      *int `json:"prompt_cache_miss_tokens,omitempty"`
	Reasoning *int `json:"reasoning_tokens,omitempty"`
}

// Observe bytes already read by the provider. Never consume or change a frame.
// Oversized/unknown frames fall back to the provider's normalized counters.
type usageProbe struct {
	usage     *WireUsage
	sse, skip bool
	buf       []byte
}

func newUsageProbe(req *http.Request, resp *http.Response) *usageProbe {
	m, _ := req.Context().Value(metricsKey{}).(*RequestMetrics)
	if m == nil || resp.StatusCode != http.StatusOK {
		return nil
	}
	return &usageProbe{usage: &m.Wire, sse: strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")}
}
func (p *usageProbe) read(data []byte, end bool) {
	if p == nil {
		return
	}
	for len(data) > 0 {
		chunk := data
		if p.sse {
			if n := bytes.IndexByte(data, '\n'); n >= 0 {
				chunk = data[:n+1]
			}
		}
		data = data[len(chunk):]
		if len(p.buf)+len(chunk) > 2<<20 {
			p.skip = true
			p.buf = nil
		}
		if !p.skip {
			p.buf = append(p.buf, chunk...)
		}
		if p.sse && chunk[len(chunk)-1] == '\n' {
			p.consume()
		}
	}
	// Some clients close immediately after the last bytes, without an EOF read.
	if end && len(p.buf) > 0 {
		p.consume()
	}
}

func (p *usageProbe) consume() {
	line := p.buf
	p.buf = p.buf[:0]
	p.skip = false
	if !bytes.Contains(line, []byte(`"usage"`)) {
		return
	}
	if p.sse {
		line = bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")))
	}
	type details struct {
		Cached    *int `json:"cached_tokens"`
		Reasoning *int `json:"reasoning_tokens"`
	}
	type usage struct {
		Hit        *int    `json:"prompt_cache_hit_tokens"`
		Miss       *int    `json:"prompt_cache_miss_tokens"`
		Read       *int    `json:"cache_read_input_tokens"`
		Prompt     details `json:"prompt_tokens_details"`
		Input      details `json:"input_tokens_details"`
		Completion details `json:"completion_tokens_details"`
		Output     details `json:"output_tokens_details"`
	}
	type envelope struct {
		Usage *usage `json:"usage"`
	}
	var v struct {
		Usage    *usage   `json:"usage"`
		Response envelope `json:"response"`
		Message  envelope `json:"message"`
	}
	if json.Unmarshal(line, &v) != nil {
		return
	}
	for _, u := range []*usage{v.Usage, v.Response.Usage, v.Message.Usage} {
		if u == nil {
			continue
		}
		for _, x := range []*int{u.Read, u.Prompt.Cached, u.Input.Cached} {
			if x != nil {
				p.usage.Cached = x
			}
		}
		if u.Hit != nil {
			p.usage.Hit = u.Hit
		}
		if u.Miss != nil {
			p.usage.Miss = u.Miss
		}
		for _, x := range []*int{u.Completion.Reasoning, u.Output.Reasoning} {
			if x != nil {
				p.usage.Reasoning = x
			}
		}
	}
}
