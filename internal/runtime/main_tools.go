package runtime

import (
	"errors"
	"os"

	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/norma/tool"
)

// Project configuration belongs to the operator, never a model turn.
func (r *Runtime) mainTools(s project.Session) []tool.CoreTool {
	out := append(r.mainReads(), r.inboxTools()...)
	out = append(out, r.messenger(s), r.receiptTool(),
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
	if r.P.Info.Mode == "auto" {
		out = append(out, r.platformUpdates())
	}
	return append(out, r.jobTools(s)...)
}

// Only direct user turns can change local materials or conversation switches.
func (r *Runtime) mainEdits(server, userText string) []tool.CoreTool {
	out := []tool.CoreTool{
		spec("conversation_create", "登记用户明确提供的本地新题，返回题号和版本。已排队不表示已经运行。", fields("name", "description", "category"), func(a args) (any, error) {
			if err := r.checkLocalInput(server, userText, a, nil); err != nil {
				return nil, err
			}
			c, _, err := r.Import(project.Input{Source: "manual", Name: a["name"], Description: a["description"], Category: a["category"]})
			return c, err
		}),
		spec("conversation_control", "按用户要求管理单题，action 为 pause、resume、start 或 cancel。detail 填原因或补充信息。", []field{{name: "challenge_id"}, choice("action", "pause", "resume", "start", "cancel"), {name: "detail", optional: true}}, func(a args) (any, error) {
			if err := r.ControlChallenge(a["challenge_id"], a["action"], a["detail"]); err != nil {
				return nil, err
			}
			return r.conversationGet(a)
		}),
		r.sourceTool(nil, ""),
	}
	return out
}

// A turn receives one capability snapshot, regardless of how the project
// was created. Internal reports never acquire the operator's edit tools.
func (r *Runtime) mainTurnTools(o Options, direct bool, userText string) []tool.CoreTool {
	var out []tool.CoreTool
	if direct {
		out = r.mainEdits(o.Server, userText)
	}
	if o.Server != "" {
		out = append(out, r.mainContestTools()...)
		if direct {
			out = append(out, ctxSpec("contest_import", "导入用户指定或委托你选定的平台题，external_ids 用逗号分隔。原件不完整时保存草稿，不派发。", fields("server", "external_ids"), r.importSelected))
		}
	}
	return out
}
