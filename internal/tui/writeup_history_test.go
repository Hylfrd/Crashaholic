package tui

import (
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/service"
)

func TestPublishedWriteupUsesMarkdown(t *testing.T) {
	rows := []service.HistoryEntry{{Position: 6, Label: "Writeup · 已发布", Text: "# 拼图报告\n\n已核对 **全部原件**。"}}
	lines, progress := renderHistory(rows, "writeup", board{}, false)
	var cache markdownCache
	var rendered strings.Builder
	for _, row := range cache.render(lines, 72, false, nil) {
		for _, span := range row {
			rendered.WriteString(span.value)
		}
	}
	text := rendered.String()
	if progress.id != 0 || progress.queued != 0 || !strings.Contains(text, "拼图报告") || !strings.Contains(text, "全部原件") || strings.Contains(text, "# 拼图报告") || strings.Contains(text, "**") {
		t.Fatal("published Markdown treated as plain text or a running turn", text)
	}
}
