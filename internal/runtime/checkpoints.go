package runtime

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

func (r *Engine) checkpointTools(s project.Session) []tool.CoreTool {
	if s.Role != "command" || s.ChallengeID == "" {
		return nil
	}
	return []tool.CoreTool{
		spec("checkpoint_save",
			"由 Command 主动保存一份做题进度 Checkpoint。何时保存、保存什么完全由 Command 决定；宿主不会因环境更新、Solver 完成或版本变化自动创建 Checkpoint。建议包含当前进度、关键产物、仍然有效的判断、未决问题和下一步，但格式不作强制。",
			fields("content"), func(a args) (any, error) {
				c, err := r.P.CreateCommandCheckpoint(s.ID, a["content"])
				if err != nil {
					return nil, err
				}
				return map[string]any{"checkpoint_id": c.ID, "challenge_id": c.ChallengeID,
					"command_session_id": c.SessionID, "version": c.Version, "revision": c.Revision,
					"created_ms": c.CreatedMS, "updated_ms": c.UpdatedMS}, nil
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
					"version": c.Version, "revision": c.Revision, "created_ms": c.CreatedMS,
					"updated_ms": c.UpdatedMS, "content": c.Content}, nil
			}),
		spec("checkpoint_list",
			"分页列出本题未删除的 Command Checkpoint 元数据；按更新时间倒序，不读取正文。",
			[]field{
				{name: "limit", min: 1, max: 100, optional: true, description: "每页数量，默认 10，最大 100。"},
				{name: "offset", min: 0, max: 1<<53 - 1, optional: true, description: "从 0 开始的分页偏移，默认 0。"},
			}, func(a args) (any, error) {
				limit := 10
				if a["limit"] != "" {
					n, err := strconv.Atoi(a["limit"])
					if err != nil {
						return nil, errors.New("limit 必须是整数")
					}
					limit = n
				}
				offset := 0
				if a["offset"] != "" {
					n, err := strconv.Atoi(a["offset"])
					if err != nil {
						return nil, errors.New("offset 必须是整数")
					}
					offset = n
				}
				all, total, err := r.P.CommandCheckpointsPage(s.ChallengeID, limit, offset)
				if err != nil {
					return nil, err
				}
				out := make([]map[string]any, 0, len(all))
				for _, c := range all {
					out = append(out, map[string]any{"checkpoint_id": c.ID, "command_session_id": c.SessionID,
						"version": c.Version, "revision": c.Revision, "created_ms": c.CreatedMS,
						"updated_ms": c.UpdatedMS, "bytes": len(c.Content)})
				}
				next := offset + len(out)
				hasMore := next < total
				result := map[string]any{
					"count": len(out), "returned": len(out), "total": total, "limit": limit, "offset": offset,
					"has_more": hasMore, "checkpoints": out,
				}
				if hasMore {
					result["next_offset"] = next
				}
				return result, nil
			}),
		spec("checkpoint_edit",
			"编辑本题一份未删除、当前材料版本的 Command Checkpoint。保留 checkpoint_id，内容变化时 revision 加一并更新 updated_ms；重复提交相同内容不会产生新事件。删除后的 Checkpoint 不能编辑。",
			fields("checkpoint_id", "content"), func(a args) (any, error) {
				c, changed, err := r.P.EditCommandCheckpoint(s.ID, a["checkpoint_id"], a["content"])
				if err != nil {
					if errors.Is(err, sql.ErrNoRows) {
						return nil, errors.New("未找到可编辑的 Checkpoint")
					}
					return nil, err
				}
				return map[string]any{"checkpoint_id": c.ID, "challenge_id": c.ChallengeID,
					"version": c.Version, "revision": c.Revision, "changed": changed,
					"updated_ms": c.UpdatedMS}, nil
			}),
		spec("checkpoint_delete",
			"软删除本题的一份 Command Checkpoint。删除后 read/latest/list 都不再返回正文或元数据；重复调用保持幂等。",
			fields("checkpoint_id"), func(a args) (any, error) {
				c, changed, err := r.P.DeleteCommandCheckpoint(s.ID, a["checkpoint_id"])
				if err != nil {
					if errors.Is(err, sql.ErrNoRows) {
						return nil, errors.New("未找到该题目的 Checkpoint")
					}
					return nil, err
				}
				return map[string]any{"checkpoint_id": c.ID, "deleted": c.DeletedMS != 0,
					"changed": changed, "deleted_ms": c.DeletedMS}, nil
			}),
	}
}
