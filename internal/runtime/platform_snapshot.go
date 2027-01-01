package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
)

// snapshotEventBatch turns a point-in-time competition snapshot into the same
// canonical event shape used by MCP adapters. Event IDs include the snapshot
// digest, so repeated polls deduplicate and changes produce one new batch.
func snapshotEventBatch(challenges []map[string]any) (*contest.EventBatch, error) {
	raw, err := json.Marshal(challenges)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	cursor := "snapshot:" + hex.EncodeToString(sum[:12])
	batch := &contest.EventBatch{Cursor: cursor, Events: []contest.PlatformEvent{}}
	now := time.Now().UTC()
	for _, challenge := range challenges {
		code, _ := challenge["unique_code"].(string)
		code = strings.TrimSpace(code)
		if code == "" {
			return nil, errors.New("比赛接口返回了缺少 unique_code 的题目")
		}
		data := make(map[string]any, len(challenge)+1)
		for key, value := range challenge {
			if key == "description" {
				continue
			}
			data[key] = value
		}
		data["unique_code"] = code
		batch.Events = append(batch.Events, contest.PlatformEvent{
			ID:         cursor + ":" + code,
			Type:       "challenge.snapshot",
			Route:      "auto_admit",
			OccurredAt: now,
			Subject:    &contest.EventSubject{Kind: "challenge", ID: code, Name: code},
			Data:       data,
		})
	}
	return batch, nil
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
