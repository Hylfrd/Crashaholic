package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExecutionDetailsAreAllowlisted(t *testing.T) {
	from := func(name string, a map[string]any) string {
		raw, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		return executionInput(name, raw)
	}
	got := from("read_file", map[string]any{"area": "source", "path": "attachments/资料/例子.txt", "offset": 42, "limit": 50, "text": "private-output"})
	for _, part := range []string{"source", "attachments/资料/例子.txt", "42", "50"} {
		if !strings.Contains(got, part) {
			t.Fatal(got)
		}
	}
	for _, p := range []string{"../notes.txt", "/etc/passwd", ".env", "a/b/private.pem", "192.0.2.1/file.txt", "https://name:pass@example.invalid/path", "api_key.txt", "a\nB.txt", "secret.txt", "mcp_token.txt", "arbitrary://host/path", "secret=foo", "host.example.invalid/log.txt"} {
		if v := from("publish_file", map[string]any{"path": p}); v != "" {
			t.Errorf("unsafe path exposed: %q", v)
		}
	}
	shell := from("bash", map[string]any{"command": "python3 -u -c 'print(private_input)' --token=private-text; cat other", "timeout_ms": 900})
	if shell != "程序：python3\n选项：-u、-c\n超时 (ms)：900" {
		t.Fatal(shell)
	}
	args := from("send_message", map[string]any{"message": "private-message", "area": "source", "offset": 42})
	if args != "" {
		t.Fatal("sent untrusted message fields", args)
	}
	for _, tc := range []struct {
		name, raw string
		fail      bool
		want      string
	}{
		{"mcp__project_demo__list_challenges", `{"data":{"page":"2","challenges":[{"name":"private-statement"}]}}`, false, "目录项：1"},
		{"contest_import", `[{"state":"pending","error":"private-error","attachments":2}]`, false, "待补 · 附件 2"},
		{"bash", `{"status":"failed","exit_code":127,"output":"private-output"}`, true, "退出码：127"},
		{"task_output", `{"status":"running","exit_code":-1,"output":"private-output"}`, false, "进程状态：running"},
		{"read_file", `{"text":"private-file","next_byte_offset":800,"truncated":true}`, false, "下页字节：800"},
		{"list_files", `{"entries":["private-a","private-b"]}`, false, "目录项：2"},
		{"mcp__demo__missing", "permission denied: https://private-host.invalid", true, "权限不足"},
		{"task_stop", "private-message", true, "原文已隐藏"},
	} {
		s := executionResult(tc.name, tc.raw, tc.fail)
		if strings.Contains(s, "private") || !strings.Contains(s, tc.want) {
			t.Fatalf("unexpected %s result: %q", tc.name, s)
		}
	}
}
