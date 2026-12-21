package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/service"
	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestLiveReplyVisibility(t *testing.T) {
	rows := []service.HistoryEntry{
		{ID: 5, Position: 0, Label: "会话回报", Detail: "running", StartedMS: 10},
		{ID: 5, Position: 3, Text: "未完成的内部回报", StartedMS: 10},
	}
	lines, p := renderHistory(rows, "main", board{}, false)
	if len(lines) != 1 || lines[0].Label != "简讯" || p.text != "" || p.update(rows[1]) {
		t.Fatal("folded notification exposed a partial response")
	}
	_, p = renderHistory(rows, "main", board{}, true)
	if p.text != rows[1].Text {
		t.Fatal("expanded response missing")
	}
	if p.update(service.HistoryEntry{ID: 4, StartedMS: 10, Position: 3, Text: "过期消息"}) {
		t.Fatal("preview attached to wrong turn")
	}
	rows[0].Detail = "completed"
	rows = append(rows, service.HistoryEntry{ID: 5, Position: 1, Label: "Main", Text: "完整回复"})
	lines, p = renderHistory(rows, "main", board{}, true)
	if len(lines) != 2 || lines[1].Text != "完整回复" || p.text != "" {
		t.Fatal("stale preview survived completion")
	}
}

func TestLiveProjectLayout(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	a := &app{cfg: cfg, screen: screen, backend: &backend{}, board: board{
		Mode: "manual", Phase: "运行中",
		Topics: []topic{
			{ID: "main", Sessions: []session{{ID: "main", Role: "main", State: "running"}}},
			{ID: "a", FlagStatus: "DELIVERED"},
			{ID: "b", FlagStatus: "ACCEPTED"},
		},
	}}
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
	for _, w := range []int{72, 120} {
		screen.SetSize(w, 20)
		a.progress = turnProgress{id: 1, startedMS: time.Now().UnixMilli(), text: "公开回复片段"}
		got := draw()
		for _, label := range []string{"公开回复片段", "正在回复", "本地 1", "通过 1/2"} {
			if !strings.Contains(got, label) {
				t.Fatalf("missing %s at %d: %s", label, w, got)
			}
		}
		a.progress.text, a.progress.tool = "", "project_status"
		if got := draw(); !strings.Contains(got, "调用 project_status") || strings.Contains(got, "公开回复片段") {
			t.Fatalf("tool label at %d: %s", w, got)
		}
		a.panelOptions = &projectPanel{first: projectWriteups, row: projectWriteups, zone: time.UTC}
		a.projectKey(tcell.NewEventKey(tcell.KeyUp, 0, 0))
		if got := draw(); a.panelOptions.row != projectSave || strings.Contains(got, "比赛时区") || !strings.Contains(got, "生成 Writeup") {
			t.Fatalf("manual project settings at %d: %s", w, got)
		}
		a.panelOptions = nil
	}
}
