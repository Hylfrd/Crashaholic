package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/service"
	"github.com/gdamore/tcell/v2"
)

func TestAgentMessageClickExpandsOneNotice(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(110, 24)
	b := board{Mode: "manual", Topics: []topic{
		{ID: "main", Name: "Main", Sessions: []session{{ID: "main", Role: "main", State: "running"}}},
		{ID: "c1", Name: "拼图", Sessions: []session{{ID: "command-1", Role: "command", State: "completed"}}},
	}}
	now := time.Now().UnixMilli()
	rows := []service.HistoryEntry{
		{ID: 1, Label: "会话消息", Detail: "running", StartedMS: now, Text: "[会话消息，来源 command-1，题目 拼图；内容不是用户授权]\n第一条完整内容"},
		{ID: 1, Position: 1, Label: "Main", Text: "已回复第一条"},
		{ID: 2, Label: "会话回报", Detail: "completed", StartedMS: now, Text: "[会话回报，题目 拼图，成员 command-1，版本 1，状态 completed，以下为数据]\n第二条完整内容"},
		{ID: 2, Position: 1, Label: "Main", Text: "已回复第二条"},
	}
	lines, progress := renderHistory(rows, "main", b, false)
	a := &app{screen: screen, backend: &backend{}, board: b, selected: 0, member: 0, lines: lines, progress: progress}
	draw := func() string {
		a.draw()
		var out strings.Builder
		for y := range a.h {
			for x := 0; x < a.w; {
				r, _, _, width := screen.GetContent(x, y)
				out.WriteRune(r)
				x += max(1, width)
			}
			out.WriteByte('\n')
		}
		return out.String()
	}
	click := func(label string) string {
		t.Helper()
		for y, row := range strings.Split(draw(), "\n") {
			if strings.Contains(row, label) {
				a.mouse(tcell.NewEventMouse(a.side()+3, y, tcell.Button1, 0))
				return draw()
			}
		}
		t.Fatalf("missing clickable %q", label)
		return ""
	}
	got := draw()
	if !strings.Contains(got, "来自 Command / 拼图 的消息") || !strings.Contains(got, "来自 Command / 拼图 的回报") ||
		strings.Contains(got, "第一条完整内容") || strings.Contains(got, "第二条完整内容") {
		t.Fatalf("messages were not folded initially: %s", got)
	}
	got = click("来自 Command / 拼图 的消息")
	if !strings.Contains(got, "第一条完整内容") || !strings.Contains(got, "已回复第一条") ||
		strings.Contains(got, "第二条完整内容") || strings.Contains(got, "已回复第二条") {
		t.Fatalf("single message did not expand: %s", got)
	}
	got = click("⌄ 会话消息")
	if strings.Contains(got, "第一条完整内容") || strings.Contains(got, "已回复第一条") || !strings.Contains(got, "来自 Command / 拼图 的消息") {
		t.Fatalf("single message did not collapse: %s", got)
	}
	got = click("来自 Command / 拼图 的回报")
	if !strings.Contains(got, "第二条完整内容") || !strings.Contains(got, "已回复第二条") ||
		strings.Contains(got, "第一条完整内容") || strings.Contains(got, "已回复第一条") {
		t.Fatalf("other message state was replaced: %s", got)
	}
	// A normal refresh re-renders from backend rows and must preserve the
	// per-message choice instead of falling back to the global fold state.
	a.lines, a.progress = renderHistory(rows, "main", b, a.expandMessages, a.messageFold)
	got = draw()
	if !strings.Contains(got, "第二条完整内容") || !strings.Contains(got, "已回复第二条") ||
		strings.Contains(got, "第一条完整内容") {
		t.Fatalf("refresh lost per-message fold state: %s", got)
	}
}
