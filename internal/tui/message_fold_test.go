package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/service"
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

func TestSystemBatchFoldsWithoutHidingMainReply(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(110, 24)
	b := board{Mode: "auto"}
	now := time.Now().UnixMilli()
	rows := []service.HistoryEntry{
		{ID: 10, Label: "系统", Detail: "running", StartedMS: now, Text: "[自动接题批次 d0fd3f05-aaf0-40f1-b8bb-54095424aa6b]\n统一事件流报告了 2 道尚未登记的题目，已为本批次预留：\n- external_id=case-1，题名=第一题\n- external_id=case-2，题名=第二题"},
		{ID: 10, Position: 1, Label: "Main", Text: "本批暂缓登记，等待环境释放"},
	}
	lines, progress := renderHistory(rows, "main", b, false)
	a := &app{screen: screen, backend: &backend{}, board: b, selected: 0, member: 0, lines: lines, progress: progress}
	draw := func() string {
		t.Helper()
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
	if !strings.Contains(got, "自动接题批次 d0fd3f05… · 2 道题") || !strings.Contains(got, "本批暂缓登记") ||
		strings.Contains(got, "统一事件流") || strings.Contains(got, "external_id") {
		t.Fatalf("system batch was not folded independently: %s", got)
	}
	got = click("自动接题批次 d0fd3f05… · 2 道题")
	if !strings.Contains(got, "统一事件流报告了 2 道") || !strings.Contains(got, "external_id=case-1") || !strings.Contains(got, "本批暂缓登记") {
		t.Fatalf("single system batch did not expand: %s", got)
	}
	got = click("⌄ 系统")
	if strings.Contains(got, "external_id=case-1") || !strings.Contains(got, "自动接题批次 d0fd3f05… · 2 道题") {
		t.Fatalf("single system batch did not collapse: %s", got)
	}
	lines, progress = renderHistory(rows, "main", b, true)
	a.lines, a.progress = lines, progress
	if got = draw(); !strings.Contains(got, "external_id=case-1") || !strings.Contains(got, "本批暂缓登记") {
		t.Fatalf("global message expansion did not reveal system batch: %s", got)
	}
}
