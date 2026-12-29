package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/service"
	"github.com/gdamore/tcell/v2"
)

func TestTimelineFoldingAndReceipts(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	a := app{screen: screen, backend: &backend{}, board: board{Mode: "manual", Topics: []topic{
		{ID: "main", Sessions: []session{{ID: "main", Role: "main", State: "running"}}},
	}}}
	now := time.Now().UnixMilli()
	events := []service.HistoryEntry{
		{ID: 1, Label: "你", Text: "查看进展", Detail: "running", StartedMS: now - 1700},
		{ID: 1, ActivityID: 21, Position: 4, Label: "conversation_create", StartedMS: now - 1510, EndedMS: now - 1400, Detail: "completed", Text: "已登记拼图", Instruction: "原始参数：创建拼图", Result: "原始返回：编号 041"},
		{ID: 1, ActivityID: 22, Position: 4, Label: "read_file", StartedMS: now - 1400, EndedMS: now - 200, Detail: "failed", Text: "缺少图块", Instruction: "原始参数：读取 part2.png", Result: "原始返回：文件不存在"},
		{ID: 2, Position: 5, Label: "项目回执", Text: "拼图已派发，待补 1 件"},
		{ID: 1, ActivityID: 23, Position: 4, Label: "inbox", StartedMS: now - 100, Detail: "running"},
		{ID: 1, Position: 3, StartedMS: now - 1700, ActivityVersion: 4, Text: "公开片段"},
	}
	a.lines, a.progress = renderHistory(events, "main", a.board, false)
	if a.progress.actions != 3 || a.progress.activityVersion != 4 {
		t.Fatalf("timeline metadata: %+v", a.progress)
	}
	draw := func() string {
		a.draw()
		var b strings.Builder
		for y := 0; y < a.h; y++ {
			for x := 0; x < a.w; {
				r, _, _, width := screen.GetContent(x, y)
				b.WriteRune(r)
				x += max(1, width)
			}
			b.WriteByte('\n')
		}
		return b.String()
	}
	press := func(key rune) string {
		a.key(tcell.NewEventKey(tcell.KeyRune, key, 0))
		return draw()
	}
	click := func(label string) string {
		t.Helper()
		for y, txt := range strings.Split(draw(), "\n") {
			if strings.Contains(txt, label) {
				a.mouse(tcell.NewEventMouse(a.side()+3, y, tcell.Button1, 0))
				return draw()
			}
		}
		t.Fatalf("missing clickable %q", label)
		return ""
	}
	for _, width := range []int{72, 120} {
		screen.SetSize(width, 24)
		got := draw()
		for _, s := range []string{"2 项工具调用", "1 异常", "拼图已派发，待补 1 件", "T 展开工具", "公开片段"} {
			if !strings.Contains(got, s) || strings.Contains(got, "read_file") {
				t.Fatalf("collapsed %d failed on %q: %s", width, s, got)
			}
		}
		display := strings.Split(got, "\n")
		if !strings.Contains(display[a.h-1], "T 展开工具") || !strings.Contains(display[a.h-1], "H 展开消息") || strings.Contains(display[a.h-4], "展开") {
			t.Fatal("T/H not in footer", got)
		}
		got = press('T')
		if strings.Contains(got, "part2.png") || strings.Contains(got, "本地编号") || strings.Contains(got, "原始参数") || strings.Contains(got, "原始返回") {
			t.Fatal("full details must start folded")
		}
		for _, s := range []string{"conversation_create", "已完成  110ms", "失败  1.2s", "拼图已派发，待补 1 件", "inbox  运行中", "公开片段", "T 收起工具"} {
			if !strings.Contains(got, s) {
				t.Fatalf("expanded %d failed on %q: %s", width, s, got)
			}
		}
		if strings.Index(got, "read_file") > strings.Index(got, "拼图已派发") || strings.Index(got, "拼图已派发") > strings.Index(got, "inbox") {
			t.Fatal("receipt order changed")
		}
		a.mouse(tcell.NewEventMouse(3, a.h-1, tcell.Button1, 0))
		if got := draw(); a.expandTools || strings.Contains(got, "read_file") {
			t.Fatalf("mouse collapse failed: %s", got)
		}
		got = click("2 项工具调用")
		if !strings.Contains(got, "read_file") || strings.Contains(got, "inbox") {
			t.Fatal("single group expansion failed", got)
		}
		got = click("read_file")
		if !strings.Contains(got, "原始参数：读取 part2.png") || !strings.Contains(got, "原始返回：文件不存在") ||
			strings.Contains(got, "结果：文件不存在") || strings.Contains(got, "总历时") ||
			strings.Contains(got, "执行摘要") || strings.Contains(got, "模型指令") ||
			strings.Contains(got, "本地编号") || strings.Contains(got, "原始参数：创建拼图") || strings.Contains(got, "缺少图块") {
			t.Fatal("expected exactly one expanded call", got)
		}
		got = click("read_file")
		if strings.Contains(got, "part2.png") {
			t.Fatal("click failed to close call", got)
		}
		got = click("2 项工具调用")
		if strings.Contains(got, "conversation_create") || !strings.Contains(got, "公开片段") {
			t.Fatal("single group collapse failed", got)
		}
		a.resetToolFolds()
	}
}

func TestTimelineDoesNotRevealFoldedMainActivity(t *testing.T) {
	rows := []service.HistoryEntry{
		{ID: 9, Label: "会话回报", Detail: "running"},
		{ID: 9, Position: 4, Label: "read_file", Text: "内部工具摘要", Detail: "completed"},
		{ID: 9, Position: 3, Text: "内部临时回复"},
	}
	lines, p := renderHistory(rows, "main", board{}, false)
	if len(lines) != 1 || lines[0].Label != "简讯" || p.actions != 0 || p.text != "" {
		t.Fatal("internal activity leaked")
	}
	lines, p = renderHistory(rows, "main", board{}, true)
	if len(lines) != 2 || p.actions != 1 || p.text != "内部临时回复" {
		t.Fatal("missing expanded activity")
	}
}
