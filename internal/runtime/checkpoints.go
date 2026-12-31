package runtime

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

func (r *Runtime) checkpointTools(s project.Session) []tool.CoreTool {
	if s.Role != "command" || s.ChallengeID == "" {
		return nil
	}
	return []tool.CoreTool{
		spec("checkpoint_save",
			"由 Command 主动保存一份不可变做题进度 Checkpoint。何时保存、保存什么完全由 Command 决定；宿主不会因环境更新、Solver 完成或版本变化自动创建 Checkpoint。建议包含当前进度、关键产物、仍然有效的判断、未决问题和下一步，但格式不作强制。",
			fields("content"), func(a args) (any, error) {
				content := strings.TrimSpace(a["content"])
				if content == "" {
					return nil, errors.New("checkpoint 内容不能为空")
				}
				if len(content) > 128<<10 {
					return nil, errors.New("checkpoint 内容超过 128 KiB")
				}
				c, err := r.P.SaveCommandCheckpoint(s.ID, content)
				if err != nil {
					return nil, err
				}
				if err = r.P.Emit("command_checkpoint_saved", c.ChallengeID, c.SessionID, c.ID); err != nil {
					return nil, err
				}
				return map[string]any{"checkpoint_id": c.ID, "challenge_id": c.ChallengeID,
					"command_session_id": c.SessionID, "version": c.Version, "created_ms": c.CreatedMS}, nil
			}),
		spec("checkpoint_read",
			"读取本题的一份 Command Checkpoint；省略 checkpoint_id 时读取最新一份。读取不会改变生命周期，也不会自动新建或替换 Command。",
			[]field{{name: "checkpoint_id", optional: true, description: "省略时读取本题最新 Checkpoint。"}}, func(a args) (any, error) {
				var c project.CommandCheckpoint
				var err error
				if strings.TrimSpace(a["checkpoint_id"]) == "" {
					c, err = r.P.LatestCommandCheckpoint(s.ChallengeID)
				} else {
					c, err = r.P.CommandCheckpoint(a["checkpoint_id"], s.ChallengeID)
				}
				if errors.Is(err, sql.ErrNoRows) {
					return nil, errors.New("本题还没有 Command Checkpoint")
				}
				if err != nil {
					return nil, err
				}
				return map[string]any{"checkpoint_id": c.ID, "command_session_id": c.SessionID,
					"version": c.Version, "created_ms": c.CreatedMS, "content": c.Content}, nil
			}),
		spec("checkpoint_list",
			"列出本题最近的 Command Checkpoint 元数据；不读取全部正文。",
			[]field{{name: "limit", min: 1, max: 50, optional: true}}, func(a args) (any, error) {
				limit := 10
				if a["limit"] != "" {
					n, err := strconv.Atoi(a["limit"])
					if err != nil {
						return nil, errors.New("limit 必须是整数")
					}
					limit = n
				}
				all, err := r.P.CommandCheckpoints(s.ChallengeID, limit)
				if err != nil {
					return nil, err
				}
				out := make([]map[string]any, 0, len(all))
				for _, c := range all {
					out = append(out, map[string]any{"checkpoint_id": c.ID, "command_session_id": c.SessionID,
						"version": c.Version, "created_ms": c.CreatedMS, "bytes": len(c.Content)})
				}
				return map[string]any{"count": len(out), "checkpoints": out}, nil
			}),
	}
}
