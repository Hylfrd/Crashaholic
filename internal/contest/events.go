package contest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// EventStreamTool is the single platform-neutral MCP contract consumed by
// ctfagent. Concrete competition adapters translate upstream-specific tools
// into this stream; Runtime never guesses list, hint or announcement methods.
const EventStreamTool = "sync_events"

type PlatformEvent struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Route      string         `json:"route"`
	OccurredAt time.Time      `json:"occurred_at"`
	Subject    *EventSubject  `json:"subject,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
}

type EventSubject struct {
	Kind string `json:"kind,omitempty"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

type EventBatch struct {
	Cursor  string          `json:"cursor"`
	Reset   bool            `json:"reset,omitempty"`
	HasMore bool            `json:"has_more,omitempty"`
	Events  []PlatformEvent `json:"events"`
	// Snapshot is local bookkeeping for adapters that synthesize events from a
	// point-in-time list operation. It is never serialized into platform data.
	Snapshot []SnapshotState `json:"-"`
}

type SnapshotState struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
	Hidden bool   `json:"hidden,omitempty"`
}

// SyncEvents long-polls the adapter's canonical event stream. wait may be
// rounded up to milliseconds and is bounded by the adapter.
func (c *Client) SyncEvents(ctx context.Context, cursor string, wait time.Duration, limit int) (*EventBatch, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	waitMS := int(wait / time.Millisecond)
	if waitMS < 0 {
		waitMS = 0
	}
	if waitMS > 30000 {
		waitMS = 30000
	}
	result, err := c.CallTool(ctx, EventStreamTool, map[string]any{
		"cursor": strings.TrimSpace(cursor), "wait_ms": waitMS, "limit": limit,
	})
	if err != nil {
		return nil, err
	}
	if result.IsError {
		return nil, errors.New("platform event stream returned an error")
	}
	value, err := result.Data()
	if err != nil {
		return nil, fmt.Errorf("decode platform event stream: %w", err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var batch EventBatch
	if err := json.Unmarshal(encoded, &batch); err != nil {
		return nil, fmt.Errorf("decode platform event batch: %w", err)
	}
	if batch.Events == nil {
		batch.Events = []PlatformEvent{}
	}
	for i := range batch.Events {
		event := &batch.Events[i]
		if strings.TrimSpace(event.ID) == "" {
			return nil, errors.New("platform event is missing id")
		}
		if strings.TrimSpace(event.Route) == "" {
			event.Route = "journal"
		}
		if event.OccurredAt.IsZero() {
			event.OccurredAt = time.Now().UTC()
		}
	}
	return &batch, nil
}
