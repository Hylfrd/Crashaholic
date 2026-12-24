package runtime

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/norma/tool"
)

// Project configuration belongs to the operator, never a model turn.
func (r *Runtime) mainTools(s project.Session) []tool.CoreTool {
	out := append(r.mainReads(), r.inboxTools()...)
	out = append(out, r.submitFlagTool(s))
	out = append(out, r.messenger(s), r.receiptTool(), r.listUploadsTool(), r.materialStatusTool(),
		spec("read_writeup", "按行读取当前有效报告，续读传 next_offset 或 next_byte_offset 对应的行或字节位置。", pageFields(fields("challenge_id"), false), func(a args) (any, error) {
			path, e := r.P.CurrentWriteup(a["challenge_id"])
			if e != nil || path == "" {
				return nil, errors.New("no current writeup")
			}
			f, e := os.Open(path)
			if e != nil {
				return nil, e
			}
			defer f.Close()
			return readPage(f, a, r.Config.Tools.ReadMax)
		}),
	)
	return out
}

// Only direct user turns can change local materials or conversation switches.
func (r *Runtime) mainEdits(server, userText string) []tool.CoreTool {
	out := []tool.CoreTool{
		r.conversationCreateTool(server, userText, "", nil),
		spec("conversation_control", "按用户要求管理单题，action 为 pause、resume、start 或 cancel。detail 填原因或补充信息。", []field{{name: "challenge_id"}, choice("action", "pause", "resume", "start", "cancel"), {name: "detail", optional: true}}, func(a args) (any, error) {
			if err := r.ControlChallenge(a["challenge_id"], a["action"], a["detail"]); err != nil {
				return nil, err
			}
			return r.conversationGet(a)
		}),
		r.conversationUpdateTool("", nil),
	}
	return out
}

// A turn receives one capability snapshot, regardless of how the project
// was created. Internal reports never acquire the operator's edit tools.
func (r *Runtime) mainTurnTools(o Options, direct bool, userText string) []tool.CoreTool {
	if direct {
		return r.mainEdits(o.Server, userText)
	}
	return nil
}

func (r *Runtime) listUploadsTool() tool.CoreTool {
	return spec("list_uploads", "列出 Main 已持久化的上传批次及其文件（不读取大文件正文）。后续轮可用返回的 upload_ref 调用 conversation_create 或 conversation_update；平台题的补充进入独立本地层。", nil, func(a args) (any, error) {
		main, err := r.P.Session(r.P.Info.MainID)
		if err != nil {
			return nil, err
		}
		batches, err := r.P.ListUploads(main)
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0, len(batches))
		for _, batch := range batches {
			files := make([]map[string]any, 0, len(batch.Files))
			for _, f := range batch.Files {
				files = append(files, map[string]any{
					"name": f.Name, "size": f.Size, "sha256": f.SHA256,
					"image": f.IsImage,
				})
			}
			out = append(out, map[string]any{
				"upload_ref": batch.ID, "created_ms": batch.CreatedMS,
				"consumed": batch.Consumed, "total_bytes": batch.TotalBytes,
				"files": files,
			})
		}
		return map[string]any{"count": len(out), "uploads": out}, nil
	})
}

func describeUploads(files []project.Upload) string {
	parts := make([]string, 0, len(files))
	for _, f := range files {
		parts = append(parts, fmt.Sprintf("%s (%d B)", f.Name, f.Size))
	}
	return strings.Join(parts, ", ")
}
