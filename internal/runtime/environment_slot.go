package runtime

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

var errEnvironmentSlotMissing = errors.New("当前没有设置环境槽位")

// resumeEnvironmentSlot wakes the session that requested the resource, or the
// persistent Triage when no requester is recorded. The slot revision is part
// of the idempotency key; no source revision or Command is created.
func (r *Engine) resumeEnvironmentSlot(c project.Challenge, slot project.EnvironmentSlot) (string, error) {
	var target project.Session
	env, err := r.readEnvironment(c.ID, c.Version)
	if err == nil && env.RequestedBy != "" {
		target, _ = r.P.Session(env.RequestedBy)
	}
	if target.ID == "" {
		all, listErr := r.P.Sessions(c.ID)
		if listErr != nil {
			return "", listErr
		}
		for _, candidate := range all {
			if candidate.Role == "triage" {
				target = candidate
				break
			}
		}
	}
	if target.ID == "" || target.ChallengeID != c.ID ||
		(target.Role != "triage" && target.Role != "command" && target.Role != "solver") {
		return "", nil
	}
	if _, err := r.P.DB.Exec(`UPDATE challenge_control SET reason='',detail=''
 WHERE challenge_id=? AND (
   reason=? OR
   (reason='needs_human' AND (lower(detail) LIKE '%environment%' OR detail LIKE '%环境%'))
 )`, c.ID, ReasonWaitingEnvironment); err != nil {
		return "", err
	}
	key := fmt.Sprintf("environment-ready:%s:%d:%s", c.ID, slot.Revision, target.ID)
	msg := fmt.Sprintf("[环境槽位 primary 已就绪 revision=%d]\n环境连接数据已写入 primary 槽位。题目材料版本仍为 v%d，不要等待或创建新版本。请读取当前环境并恢复原任务；已有本地 PoC 时直接复用它继续执行。连接数据只用于本题，不复制到 shared、Writeup 或公开回复。",
		slot.Revision, c.Version)
	if _, err := r.enqueuePriority(target, msg, key, 100); err != nil {
		return "", err
	}
	return target.ID, nil
}

// currentEnvironment returns the mutable slot visible to a challenge session.
// Legacy source/environment.json is only a read fallback for projects created
// before slots existed; new environment delivery never publishes a source
// revision.
func (r *Engine) currentEnvironment(s project.Session, slot string) (project.EnvironmentSlot, error) {
	if s.ChallengeID == "" {
		return project.EnvironmentSlot{}, errors.New("当前会话不属于具体题目")
	}
	e, err := r.P.EnvironmentSlot(s.ChallengeID, slot)
	if err == nil {
		return e, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return project.EnvironmentSlot{}, err
	}
	raw, readErr := os.ReadFile(filepath.Join(s.SourceDir, "environment.json"))
	if readErr != nil {
		return project.EnvironmentSlot{}, errEnvironmentSlotMissing
	}
	return project.EnvironmentSlot{ChallengeID: s.ChallengeID, Slot: "primary", Revision: 0,
		State: "ready", Kind: "legacy_source", Connection: strings.TrimSpace(string(raw)), UpdatedBy: "legacy"}, nil
}

func (r *Engine) readEnvironmentSlotTool(s project.Session) tool.CoreTool {
	return spec("read_environment",
		"读取本题当前可变环境槽位；默认 primary。返回 state、revision、kind 和连接数据。环境槽位独立于 source 版本，更新它不会生成新材料版本，也不会让旧会话失效。连接数据只用于当前题目，不复制到 shared、Writeup 或公开回复。",
		[]field{{name: "slot", optional: true, description: "环境槽位名，省略时为 primary。"}}, func(a args) (any, error) {
			e, err := r.currentEnvironment(s, a["slot"])
			if errors.Is(err, errEnvironmentSlotMissing) {
				slot := strings.TrimSpace(a["slot"])
				if slot == "" {
					slot = "primary"
				}
				return map[string]any{
					"challenge_id": s.ChallengeID, "slot": slot, "state": "missing", "pending": true,
					"message": "当前没有可用环境槽位；环境请求仍在 queued/starting 时不要轮询 read_environment，等待环境就绪通知。",
				}, nil
			}
			if err != nil {
				return nil, err
			}
			out := map[string]any{"challenge_id": e.ChallengeID, "slot": e.Slot, "revision": e.Revision,
				"state": e.State, "kind": e.Kind, "details": e.Details, "updated_by": e.UpdatedBy, "updated_ms": e.UpdatedMS}
			if strings.TrimSpace(e.Connection) != "" {
				var value any
				if json.Unmarshal([]byte(e.Connection), &value) == nil {
					out["connection"] = value
				} else {
					out["connection"] = e.Connection
				}
			}
			return out, nil
		})
}
