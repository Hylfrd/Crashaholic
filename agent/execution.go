package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Keep terminal metadata separate from the model transcript. Every freeform
// value is omitted by default. The only displayed file paths are short local
// names in an ordinary document or code format; skip ambiguous identifiers,
// hosts, credential files, URLs and shell expressions entirely.
var (
	displayPath   = regexp.MustCompile(`^[\p{Han}a-zA-Z0-9 _./-]+$`)
	sensitivePath = regexp.MustCompile(`(?i)token|secret|passwd|password|credential|api.?key|authorization|cookie|private|id_rsa|id_ed25519|bearer|密钥|密码|凭据|[a-z0-9]{24,}|[0-9]{8,}|[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+`)
)

func executionPath(path string) string {
	if path == "." {
		return "."
	}
	if len(path) > 144 || !displayPath.MatchString(path) || sensitivePath.MatchString(path) || RedactResearchText(path) != path {
		return ""
	}
	parts := strings.Split(path, "/")
	if len(parts) > 5 {
		return ""
	}
	for i, part := range parts {
		if part == "" || strings.TrimSpace(part) != part || part[0] == '.' || strings.Contains(part, "..") {
			return ""
		}
		base, ext, ok := strings.Cut(part, ".")
		if !ok {
			continue
		}
		if i != len(parts)-1 || base == "" || !slices.Contains(strings.Fields("txt md csv tsv log json jsonl xml yml yaml html css js ts py go rs c cc cpp h java sh sql bin dat zip tar gz tar.gz 7z rar pdf png jpg jpeg gif svg wav mp3 mp4 pcap pcapng bmp webp"), strings.ToLower(ext)) {
			return ""
		}
	}
	return path
}

// Never parse or display operands, values, interpolations or a second command.
// Option spellings are literal constants, not arbitrary option-shaped input.
const commandNames = "ls find stat du pwd cat head tail sed rg grep wc sort uniq cut tr awk file strings xxd hexdump date sleep python python3 bash sh node go jq tar unzip git make gcc g++ javac java curl wget printf echo"
const commandOptions = "-a -l -h -la -al -lh -lah -alh -s -q -r -R -v -V -n -N -i -c -m -u -b -e -f -F -t -x -w -o -O -E -B -I -L -j -z -k -p -g -d --all --help --version --quiet --recursive --count --files --hidden --color --verbose --json --ignore-case --line-number"

func executionCommand(command string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(command), "\n")
	words := strings.Fields(line)
	if len(words) == 0 {
		return ""
	}
	executable := strings.TrimPrefix(strings.TrimPrefix(words[0], "/usr/bin/"), "/bin/")
	if !slices.Contains(strings.Fields(commandNames), executable) {
		return ""
	}
	details := "程序：" + executable
	var flags []string
	for _, word := range words[1:] {
		if len(flags) >= 8 {
			break
		}
		flag, _, value := strings.Cut(word, "=")
		if !slices.Contains(strings.Fields(commandOptions), flag) {
			break
		}
		flags = append(flags, flag)
		if value || flag == "-c" || flag == "-m" || flag == "-e" {
			break
		}
	}
	if len(flags) > 0 {
		details += "\n选项：" + strings.Join(flags, "、")
	}
	return details
}

type executionLines []string

func (l *executionLines) number(label string, raw json.RawMessage) {
	if len(raw) == 0 || len(raw) > 16 {
		return
	}
	var digits string
	if raw[0] == '"' {
		if json.Unmarshal(raw, &digits) != nil {
			return
		}
	} else {
		digits = string(raw)
	}
	if value, err := strconv.ParseUint(digits, 10, 53); err == nil {
		*l = append(*l, fmt.Sprintf("%s：%d", label, value))
	}
}

func (l *executionLines) enum(label string, raw json.RawMessage, allowed string) {
	var v string
	if json.Unmarshal(raw, &v) == nil && slices.Contains(strings.Fields(allowed), v) {
		*l = append(*l, label+"："+v)
	}
}

func (l *executionLines) count(label string, raw json.RawMessage) {
	var values []json.RawMessage
	if json.Unmarshal(raw, &values) == nil && values != nil {
		*l = append(*l, fmt.Sprintf("%s：%d", label, len(values)))
	}
}

func (l executionLines) text() string {
	text := strings.Join(l, "\n")
	if len(text) > 1024 || RedactResearchText(text) != text {
		return ""
	}
	return text
}

// Only recognize catalog methods behind project aliases. All other MCP
// responses remain opaque to the detail view.
func displayMethod(name string) string {
	if strings.HasPrefix(name, "mcp__project_") {
		_, method, ok := strings.Cut(strings.TrimPrefix(name, "mcp__project_"), "__")
		if ok {
			switch method {
			case "list_challenges", "list_categories", "list_contests", "get_challenge":
				return method
			}
		}
	}
	return name
}

func executionInput(name string, raw []byte) string {
	name = displayMethod(name)
	var in map[string]json.RawMessage
	if len(raw) > 1<<20 || json.Unmarshal(raw, &in) != nil {
		return ""
	}
	var lines executionLines
	switch name {
	case "bash", "task_start":
		var cmd string
		if json.Unmarshal(in["command"], &cmd) == nil {
			if d := executionCommand(cmd); d != "" {
				lines = append(lines, d)
			}
		}
		lines.number("超时 (ms)", in["timeout_ms"])
	case "read_file", "write_file", "list_files", "publish_file", "read_attachment", "read_writeup":
		lines.enum("区域", in["area"], "work source shared")
		key := "path"
		if name == "read_attachment" {
			key = "name"
		}
		var path string
		if json.Unmarshal(in[key], &path) == nil {
			if f := executionPath(path); f != "" {
				lines = append(lines, "相对路径："+f)
			}
		}
		lines.enum("格式", in["format"], "auto text base64")
		lines.number("起始字节", in["byte_offset"])
		if name == "list_files" {
			lines.number("起始序号", in["offset"])
		} else {
			lines.number("起始行", in["offset"])
		}
		lines.number("读取上限", in["limit"])
	case "conversation_list", "session_list", "session_history", "project_events", "inbox", "material_drafts", "delivery_history", "platform_updates", "list_challenges", "list_contests", "list_categories", "contest_catalog":
		lines.enum("筛选", in["filter"], "all unread")
		lines.enum("目录", in["kind"], "challenges categories contests challenge announcement")
		lines.enum("内容类型", in["part"], "message result")
		for _, key := range []string{"page", "offset", "byte_offset", "before", "after", "turn_id", "limit"} {
			lines.number(key, in[key])
		}
	case "conversation_update":
		lines.number("材料版本", in["expected_version"])
	case "conversation_control":
		lines.enum("操作", in["action"], "start pause resume cancel")
	case "delegate_agent":
		lines.enum("角色", in["role"], "solver command")
	case "research_status":
		lines.enum("本轮状态", in["status"], "active completed waiting blocked")
		lines.count("证据数", in["evidence_ids"])
	case "inbox_ack":
		lines.number("事件序号", in["event_id"])
	}
	return lines.text()
}

func executionFailure(text string) string {
	// The diagnostic may include a complete command, URL or API response.
	// Classify only; never pass through even a clipped error string.
	if len(text) > 2048 {
		text = text[:2048]
	}
	first, _, _ := strings.Cut(strings.ToLower(text), "\n")
	for _, pair := range [][2]string{
		{"invalid arguments", "参数校验未通过"}, {"invalid area or path", "文件区域或路径无效"},
		{"permission denied", "权限不足"}, {"access denied", "权限不足"}, {"links are not available", "不允许读取链接"},
		{"no such file", "文件不存在"}, {"not found", "未找到对应记录"}, {"不存在", "未找到对应记录"},
		{"deadline exceeded", "超过时限"}, {"timeout", "超过时限"}, {"超时", "超过时限"},
		{"cancel", "操作已取消"}, {"interrupted", "操作中断"}, {"暂停", "项目或题目已暂停"},
		{"project paused", "项目已暂停或不在运行时间内"}, {"version", "版本不匹配"}, {"版本", "版本不匹配"},
		{"too large", "数据超出限制"}, {"unavailable", "服务不可用"}, {"schema", "数据结构不匹配"},
	} {
		if strings.Contains(first, pair[0]) {
			return "失败类型：" + pair[1]
		}
	}
	return "失败类型：工具报告错误（原文已隐藏）"
}

func executionResult(name, text string, failed bool) string {
	name = displayMethod(name)
	var out map[string]json.RawMessage
	if len(text) <= 256<<10 {
		_ = json.Unmarshal([]byte(text), &out)
	}
	if failed && (name != "bash" && name != "task_start" && name != "task_output" && name != "task_stop" || out == nil) {
		return executionFailure(text)
	}
	var lines executionLines
	switch name {
	case "bash", "task_start", "task_output", "task_stop":
		lines.enum("进程状态", out["status"], "running completed failed stopped timed_out")
		var code int
		if s := string(out["exit_code"]); s != "" && s != "null" && json.Unmarshal(out["exit_code"], &code) == nil && code >= 0 && code <= 255 {
			lines = append(lines, fmt.Sprintf("退出码：%d", code))
			if code == 126 {
				lines = append(lines, "失败类型：程序无法执行")
			}
			if code == 127 {
				lines = append(lines, "失败类型：命令不可用")
			}
		}
		if failed && len(lines) == 0 {
			return executionFailure(text)
		}
	case "list_files", "read_file", "read_writeup", "read_attachment", "session_history":
		lines.count("目录项", out["entries"])
		lines.count("记录数", out["items"])
		lines.number("文件大小 (B)", out["size"])
		lines.number("起始位置", out["offset"])
		lines.number("下页行号或序号", out["next_offset"])
		lines.number("下页字节", out["next_byte_offset"])
		lines.number("下页游标", out["next_before"])
		if string(out["truncated"]) == "true" {
			lines = append(lines, "后续：仍有数据")
		}
	case "project_status":
		lines.number("题目数", out["conversations"])
		lines.number("未读消息", out["inbox_unread"])
		lines.number("已确认", out["accepted"])
		lines.number("本地交付", out["delivered_local"])
		lines.number("判定未明", out["unknown"])
	case "project_usage":
		lines.number("会话数", out["sessions"])
		lines.number("累计 Token", out["tokens"])
	case "conversation_list", "session_list", "inbox", "material_drafts", "project_events", "delivery_history", "platform_updates":
		lines.count("记录数", out["items"])
		lines.number("下页游标", out["next_before"])
		lines.number("下页序号", out["next_offset"])
	case "conversation_get", "conversation_control":
		lines.number("会话数", out["session_count"])
		lines.number("模型请求数", out["model_calls"])
		lines.enum("报告状态", out["writeup_state"], "delivered unpublished failed invalidated not_started running queued")
	case "conversation_create", "conversation_update":
		lines.number("材料版本", out["version"])
	case "team_status", "task_list":
		if len(text) <= 256<<10 {
			lines.count("记录数", json.RawMessage(text))
		}
	case "report_evidence":
		lines.count("共享文件", out["shared"])
		lines.count("成员结论", out["member_summaries"])
	case "discover_contest":
		lines.number("平台方法", out["total"])
		lines.count("本页方法", out["platform_tools"])
	case "contest_import", "material_supplement":
		if len(text) > 256<<10 {
			return ""
		}
		var batch []struct {
			State              string
			Attachments, Hints int
		}
		if json.Unmarshal([]byte(text), &batch) != nil {
			return ""
		}
		for i, r := range batch {
			if i >= 12 {
				lines = append(lines, fmt.Sprintf("另有 %d 项", len(batch)-i))
				break
			}
			state := map[string]string{"pending": "待补", "queued": "已入队", "unchanged": "未变", "failed": "失败"}[r.State]
			if state != "" && r.Attachments >= 0 && r.Hints >= 0 {
				lines = append(lines, fmt.Sprintf("%02d  %s · 附件 %d · 提示 %d", i+1, state, r.Attachments, r.Hints))
			}
		}
	case "contest_catalog", "list_challenges", "list_contests", "list_categories", "get_challenge":
		for _, k := range []string{"catalog", "data"} {
			if v := out[k]; len(v) > 0 {
				var inner map[string]json.RawMessage
				if json.Unmarshal(v, &inner) == nil && inner != nil {
					out = inner
				}
			}
		}
		for _, k := range []string{"items", "challenges", "contests", "categories"} {
			lines.count("目录项", out[k])
		}
		lines.count("附件", out["attachments"])
		lines.count("提示", out["hints"])
		lines.number("页码", out["page"])
		lines.number("总页数", out["total_pages"])
		lines.number("总数", out["total"])
	}
	return lines.text()
}
