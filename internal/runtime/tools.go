package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

func (r *Engine) tools(s project.Session) []tool.CoreTool {
	if s.Role == "main" {
		return r.mainTools(s)
	}
	out := r.CoreRoleTools(s)
	if controller, ok := r.mainController(); ok {
		return append(out, controller.RoleTools(r, s)...)
	}
	if r.P.Info.Mode == "manual" {
		if s.Role == "triage" || s.Role == "command" || s.Role == "solver" {
			out = append(out, r.requestUserHelpTool(s))
		}
	}
	return out
}

// CoreRoleTools are the mode-independent capabilities supplied to solving
// roles. Concrete runtimes append their own tools through MainController.
func (r *Engine) CoreRoleTools(s project.Session) []tool.CoreTool {
	if s.Role == "main" {
		return nil
	}
	publishDescription := "将自己的文件以不可覆盖的快照共享给同题其他会话。返回 path（共享路径）、artifact_id 和 markdown 链接文本。"
	fileArgs := []field{choice("area", "source", "work", "shared"), {name: "path"}}
	out := []tool.CoreTool{
		r.messenger(s),
		spec("list_files", "按名称分页列出目录。path 相对所选 area 的根目录，根目录用 .；不要在前面再拼 area 名或 v001/ 版次目录（source 根下直接写附件名或子目录）。有后续时将 next_offset 传给 offset。", pageFields(fileArgs, true), func(a args) (any, error) { return r.file(s, a, "list") }),
		spec("read_file", "按行读取，首行为 1。path 相对所选 area 的根目录，不要再拼 area 名或 v001/ 版次目录（例如 source 附件直接写 filename.bin）。续页传 next_offset，长行或二进制改传 next_byte_offset 给 byte_offset。二进制默认只预览，指定 base64 可按字节读取。", pageFields(fileArgs, false), func(a args) (any, error) { return r.file(s, a, "read") }),
		spec("write_file", "保存自己工作区内的文本文件", fields("path", "text"), func(a args) (any, error) { a["area"] = "work"; return r.file(s, a, "write") }),
		spec("publish_file", publishDescription, fields("path"), func(a args) (any, error) {
			if !validPath(a["path"]) {
				return nil, errors.New("invalid path")
			}
			rel, artifactID, err := r.P.PublishWithID(s.ID, a["path"])
			if err != nil {
				return nil, err
			}
			name := filepath.Base(a["path"])
			return map[string]any{
				"path": rel, "artifact_id": artifactID,
				"markdown": "[下载/查看 " + name + "](artifact:" + artifactID + ")",
			}, nil
		}),
		spec("team_status", "同题状态。solver_limit 是全题共用上限，pending 是排队消息数。initial_scope 仅首派，pending_scope 尚未接手；改派以 current_scope 和 confirmed_id 为准。", nil, func(args) (any, error) { return r.team(s.ChallengeID) }),
	}

	if s.Role == "triage" || s.Role == "command" {
		out = append(out, spec("reassign_solver", "向同版本直属 Solver 提议改派。scope 是公开短标题，task 写新分工。返回 pending 不等于接手，需核对 confirmed_id。", fields("session_id", "scope", "task"), func(a args) (any, error) { return r.propose(s, a) }))
		roles := []string{"solver"}
		if s.Role == "triage" {
			roles = append(roles, "command")
		}
		out = append(out, spec("delegate_agent", "委派一项工作，返回 session_id 表示已排队。每次派 solver 都新建会话，追加要求用 send_message。task 首行用「方向：简短标题」（同题可见，最多 64 字），另起行写范围、验收和交接条件。execution_mode 只用于 Solver：parallel（默认）适合离线、只读和独立实现；exclusive 用于会修改共享远端、消耗一次性机会或执行最终利用的任务，由运行时在本题授予独占执行窗口。", []field{choice("role", roles...), {name: "task"}, {name: "execution_mode", choices: []string{"parallel", "exclusive"}, optional: true, description: "Solver 执行方式；省略时为 parallel。"}}, func(a args) (any, error) {
			child, e := r.DelegateMode(s.ID, a["role"], a["task"], a["execution_mode"])
			return map[string]string{"session_id": child.ID}, e
		}))
	}
	if s.Role == "solver" {
		out = append(out, ctxSpec("confirm_assignment", "确认本会话最新改派。先核对 team_status 的 proposal_id，处理好旧任务再确认。", fields("proposal_id"), func(ctx context.Context, a args) (any, error) { return r.confirmScope(ctx, s, a) }))
	}
	if s.Role == "triage" || s.Role == "command" || s.Role == "solver" {
		out = append(out, r.requestEnvironmentTool(s))
	}
	if s.Role == "triage" || s.Role == "command" || s.Role == "solver" || isHelperRole(s.Role) {
		out = append(out, spec("report_flag", "把实际发现的候选 Flag 原样登记给 Main；任何解题角色都可使用。返回 flag_id 只表示已登记，不代表平台通过。", fields("value"), func(a args) (any, error) {
			f, _, e := r.Report(s.ID, a["value"])
			return f.ID, e
		}))
		out = append(out, spec("wait_for_environment", "确认本题必须使用容器或远程靶机，但平台当前没有可用环境配额时调用。本题会进入“等待环境”状态并停止重复唤醒；环境可用后由 Main 或用户恢复。不要用它表示普通失败、缺少材料或已经完成的工作。", []field{{name: "reason", optional: true, description: "可核对的环境缺口或配额占用情况。"}}, func(a args) (any, error) {
			return r.WaitForEnvironment(s.ID, a["reason"])
		}))
		if r.submitFlagAvailable() {
			out = append(out, r.submitFlagTool(s))
		}
	}
	if s.Role == "writeup" {
		out = append(out, spec("report_evidence", "读取本题本版的共享快照索引、成员已保存的结论及正式判定。不唤醒成员。", nil, func(args) (any, error) { return r.reportEvidence(s) }))
		out = append(out, spec("publish_writeup", "提交完整 Markdown 成稿给 Main；正文引用的 screenshots/ 截图会随成稿保存为稳定附件", fields("text"), func(a args) (any, error) {
			return "published", r.P.PublishWriteup(s.ID, a["text"])
		}))
	}
	out = append(out, r.helperCallTools(s)...)
	return out
}

func (r *Engine) messenger(s project.Session) tool.CoreTool {
	desc := "给同题其他会话或 main 发送消息。运行中的会话可在下一次模型请求时收到。返回值是排队编号，不代表对方已处理。"
	if s.Role == "main" {
		desc = "向项目内已有题目会话发送消息，包括要求当前 Writeup 会话修订。"
	}
	return spec("send_message", desc, fields("session_id", "message"), func(a args) (any, error) { return r.message(s, a["session_id"], a["message"]) })
}
func validPath(name string) bool {
	return name == "." || filepath.IsLocal(name)
}

func (r *Engine) file(s project.Session, a args, op string) (any, error) {
	dir := map[string]string{"source": s.SourceDir, "work": s.WorkDir, "shared": s.SharedDir}[a["area"]]
	path := a["path"]
	if dir == "" || !validPath(path) || (op == "write" && a["area"] != "work") {
		return nil, errors.New("invalid area or path")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if op == "write" {
		if int64(len(a["text"])) > r.Config.Tools.WriteMax {
			return nil, errors.New("file too large")
		}
		if err = root.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		return path, root.WriteFile(path, []byte(a["text"]), 0600)
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if op == "list" {
		return listPage(f, a)
	}
	return readPage(f, a, r.Config.Tools.ReadMax)
}
