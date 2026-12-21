package agent

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Public summaries use fixed labels and aggregate numbers only. Never echo
// the command, argument values, an arbitrary JSON field or the raw result.
func publicAction(name string, input []byte) string {
	var in struct {
		Command, Area string
		ExternalIDs   string `json:"external_ids"`
	}
	if len(input) > 65536 || json.Unmarshal(input, &in) != nil {
		return ""
	}
	switch name {
	case "bash", "task_start":
		switch first, _, _ := strings.Cut(strings.TrimSpace(in.Command), " "); first {
		case "sleep":
			return "等待"
		case "curl", "wget":
			return "请求文件"
		case "ls", "find", "stat", "du", "pwd":
			return "检查文件"
		case "python", "python3":
			return "运行 Python"
		case "cat", "head", "tail", "sed", "rg", "grep":
			return "查看文本"
		}
	case "list_files", "read_file":
		switch in.Area {
		case "source":
			return "题目原件"
		case "work":
			return "工作目录"
		case "shared":
			return "共享文件"
		}
	case "contest_import":
		if in.ExternalIDs != "" {
			return fmt.Sprintf("核对 %d 道题的原件", 1+strings.Count(in.ExternalIDs, ","))
		}
	case "project_status":
		return "查看项目进度"
	case "material_drafts":
		return "查看待补材料"
	case "inbox":
		return "查看会话回报"
	case "session_list":
		return "查看题目成员"
	case "conversation_get":
		return "查看题目状态"
	case "conversation_create":
		return "登记本地题目"
	}
	return ""
}

func publicResult(name, text string) string {
	if len(text) > 256<<10 {
		return ""
	}
	switch name {
	case "project_status":
		var v struct {
			Running *int `json:"running_turns"`
			Queued  int  `json:"queued_turns"`
			Drafts  int  `json:"pending_materials"`
		}
		if json.Unmarshal([]byte(text), &v) == nil && v.Running != nil {
			return fmt.Sprintf("执行中 %d · 排队 %d · 待补 %d", *v.Running, v.Queued, v.Drafts)
		}
	case "session_list", "conversation_list", "inbox", "material_drafts":
		var v struct{ Items []json.RawMessage }
		if json.Unmarshal([]byte(text), &v) == nil && v.Items != nil {
			return fmt.Sprintf("本页 %d 条", len(v.Items))
		}
	case "contest_import":
		var rows []struct{ State string }
		if json.Unmarshal([]byte(text), &rows) == nil && len(rows) > 0 {
			var ready, wait, failed int
			for _, r := range rows {
				switch r.State {
				case "queued":
					ready++
				case "pending":
					wait++
				case "failed":
					failed++
				}
			}
			return fmt.Sprintf("入队 %d · 待补 %d · 失败 %d", ready, wait, failed)
		}
	}
	return ""
}
