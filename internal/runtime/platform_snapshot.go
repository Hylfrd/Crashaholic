package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
)

type snapshotItem struct {
	ID, Name, Difficulty, Digest string
	Hidden                       bool
	Data                         map[string]any
}

type snapshotSeen struct {
	Digest string
	Hidden bool
}

// pollPlatformSnapshot turns any read-only list operation into the same
// durable event stream used by native event adapters. Event IDs are stable for
// an unchanged item, so a change to one challenge never replays every sibling.
func (r *Engine) pollPlatformSnapshot(ctx context.Context, server string, client platformSession, binding platformSourceBinding, cursor string, wait time.Duration) (*contest.EventBatch, error) {
	items, err := collectSnapshotItems(ctx, client, binding)
	if err != nil {
		return nil, err
	}
	items, err = canonicalSnapshotItems(items)
	if err != nil {
		return nil, err
	}
	cursorRaw, _ := json.Marshal(items)
	sum := sha256.Sum256(cursorRaw)
	nextCursor := "snapshot:" + hex.EncodeToString(sum[:12])
	transitionSum := sha256.Sum256([]byte(cursor + "->" + nextCursor))
	transition := hex.EncodeToString(transitionSum[:8])
	batch := &contest.EventBatch{Cursor: nextCursor, Events: []contest.PlatformEvent{}}

	seen := map[string]snapshotSeen{}
	rows, err := r.P.DB.Query("SELECT external_id,digest,hidden FROM platform_snapshot_seen WHERE server=?", server)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var state snapshotSeen
		var hidden int
		if err := rows.Scan(&id, &state.Digest, &hidden); err != nil {
			rows.Close()
			return nil, err
		}
		state.Hidden = hidden != 0
		seen[id] = state
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	current := make(map[string]bool, len(items))
	for _, item := range items {
		current[item.ID] = true
		batch.Snapshot = append(batch.Snapshot, contest.SnapshotState{ID: item.ID, Digest: item.Digest})
		if item.Hidden {
			if previous, ok := seen[item.ID]; ok && previous.Hidden {
				continue
			}
			batch.Snapshot[len(batch.Snapshot)-1].Hidden = true
			batch.Events = append(batch.Events, contest.PlatformEvent{
				ID:         "snapshot-hidden:" + transition + ":" + item.ID,
				Type:       "challenge.hidden",
				Route:      "status",
				OccurredAt: now,
				Subject:    &contest.EventSubject{Kind: "challenge", ID: item.ID},
				Data:       map[string]any{"external_id": item.ID},
			})
			continue
		}
		if previous, ok := seen[item.ID]; ok && !previous.Hidden && previous.Digest == item.Digest {
			continue
		}
		data := make(map[string]any, len(item.Data)+2)
		for key, value := range item.Data {
			data[key] = value
		}
		data["external_id"] = item.ID
		data["name"] = item.Name
		if item.Difficulty != "" {
			data["difficulty"] = item.Difficulty
		}
		batch.Events = append(batch.Events, contest.PlatformEvent{
			ID:         "snapshot:" + transition + ":" + item.ID,
			Type:       "challenge.snapshot",
			Route:      "auto_admit",
			OccurredAt: now,
			Subject:    &contest.EventSubject{Kind: "challenge", ID: item.ID, Name: item.Name},
			Data:       data,
		})
	}
	for id, previous := range seen {
		if current[id] {
			continue
		}
		if previous.Hidden {
			continue
		}
		batch.Snapshot = append(batch.Snapshot, contest.SnapshotState{ID: id, Digest: previous.Digest, Hidden: true})
		batch.Events = append(batch.Events, contest.PlatformEvent{
			ID:         "snapshot-hidden:" + transition + ":" + id,
			Type:       "challenge.hidden",
			Route:      "status",
			OccurredAt: now,
			Subject:    &contest.EventSubject{Kind: "challenge", ID: id},
			Data:       map[string]any{"external_id": id},
		})
	}
	if len(batch.Events) == 0 && cursor != "" && cursor == nextCursor {
		if !waitForPlatformPoll(ctx, wait) {
			return nil, ctx.Err()
		}
	}
	return batch, nil
}

type platformCaller interface {
	Call(context.Context, string, map[string]any) (any, error)
}

func collectSnapshotItems(ctx context.Context, client platformCaller, binding platformSourceBinding) ([]snapshotItem, error) {
	args := cloneObject(binding.Arguments)
	var out []snapshotItem
	seenPage := map[string]bool{}
	for page := 0; page < 100; page++ {
		value, err := client.Call(ctx, binding.Method, args)
		if err != nil {
			return nil, fmt.Errorf("读取平台题目快照失败：%w", err)
		}
		rawItems := value
		if binding.ItemsPath != "" {
			rawItems, err = jsonPointer(value, binding.ItemsPath)
			if err != nil {
				return nil, errors.New("平台快照 items_path 未指向列表")
			}
		}
		list, ok := rawItems.([]any)
		if !ok {
			return nil, errors.New("平台快照 items_path 必须指向 JSON 数组")
		}
		for _, raw := range list {
			object, ok := raw.(map[string]any)
			if !ok {
				return nil, errors.New("平台快照的题目项必须是 JSON 对象")
			}
			idValue, err := jsonPointer(object, binding.IDPath)
			if err != nil {
				return nil, errors.New("平台快照缺少绑定 id_path 指定的题号")
			}
			id, ok := scalarText(idValue)
			if !ok || strings.TrimSpace(id) == "" {
				return nil, errors.New("平台快照题号必须是标量")
			}
			id = strings.TrimSpace(id)
			if len(id) > 512 || strings.ContainsAny(id, "\r\n\x00") {
				return nil, errors.New("平台快照题号过长或包含控制字符")
			}
			name := id
			difficulty := ""
			hidden := false
			if binding.NamePath != "" {
				if value, err := jsonPointer(object, binding.NamePath); err == nil {
					if text, ok := scalarText(value); ok && strings.TrimSpace(text) != "" {
						name = strings.TrimSpace(text)
					}
				}
			}
			if binding.DifficultyPath != "" {
				if value, err := jsonPointer(object, binding.DifficultyPath); err == nil {
					if text, ok := scalarText(value); ok {
						difficulty = strings.TrimSpace(text)
					}
				}
			}
			if binding.HiddenPath != "" {
				if value, err := jsonPointer(object, binding.HiddenPath); err == nil {
					hidden = truthy(value)
				}
			}
			canonical, err := json.Marshal(object)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(canonical)
			out = append(out, snapshotItem{ID: id, Name: name, Difficulty: difficulty, Hidden: hidden, Digest: hex.EncodeToString(sum[:]), Data: object})
		}
		if binding.NextPath == "" {
			break
		}
		nextValue, err := jsonPointer(value, binding.NextPath)
		if err != nil || nextValue == nil {
			break
		}
		next, ok := scalarText(nextValue)
		if !ok || strings.TrimSpace(next) == "" {
			break
		}
		next = strings.TrimSpace(next)
		if seenPage[next] {
			return nil, errors.New("平台快照分页游标重复")
		}
		seenPage[next] = true
		args[binding.CursorArgument] = next
	}
	return out, nil
}

func truthy(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case json.Number:
		return v.String() != "" && v.String() != "0"
	case float64:
		return v != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "hidden", "inactive":
			return true
		}
	}
	return false
}

func canonicalSnapshotItems(items []snapshotItem) ([]snapshotItem, error) {
	byID := make(map[string]snapshotItem, len(items))
	for _, item := range items {
		if current, exists := byID[item.ID]; exists {
			if current.Digest != item.Digest {
				return nil, fmt.Errorf("平台快照包含相互矛盾的重复题号 %q", item.ID)
			}
			continue
		}
		byID[item.ID] = item
	}
	out := make([]snapshotItem, 0, len(byID))
	for _, item := range byID {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func cloneObject(in map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range in {
		out[key] = value
	}
	return out
}

func waitForPlatformPoll(ctx context.Context, wait time.Duration) bool {
	if wait <= 0 {
		return true
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
