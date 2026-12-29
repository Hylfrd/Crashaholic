package tui

import (
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/gdamore/tcell/v2"
)

func testProjectUsage() runtime.ProjectUsage {
	return runtime.ProjectUsage{
		Sessions: 3, Total: 1_500_000, Input: 1_200_000, Output: 300_000,
		CacheRead: 900_000, CacheWrite: 50_000, Requests: 12,
		Roles: []runtime.RoleUsage{
			{Role: "main", Sessions: 1, Requests: 4, Total: 500_000, Input: 400_000, Output: 100_000, CacheRead: 350_000, CacheWrite: 10_000, Tools: 3},
			{Role: "command", Sessions: 1, Requests: 3, Total: 400_000, Input: 320_000, Output: 80_000, CacheRead: 240_000, CacheWrite: 20_000, Tools: 7},
			{Role: "solver", Sessions: 1, Requests: 5, Total: 600_000, Input: 480_000, Output: 120_000, CacheRead: 310_000, CacheWrite: 20_000, Tools: 10},
		},
		Tools: runtime.ToolUsage{
			Calls: 20, Completed: 17, Failed: 2, Interrupted: 1, Running: 0,
			Top: []runtime.ToolUsageCount{
				{Name: "bash", Calls: 10, Completed: 8, Failed: 2},
				{Name: "mcp__project_reviewctf__web_search", Calls: 6, Completed: 6},
				{Name: "read_file", Calls: 4, Completed: 3, Failed: 1},
			},
		},
	}
}

func TestProjectTokenDialogOpensFromTopRightAndKey(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(110, 24)
	s := session{ID: "solver-1", Role: "solver", State: "completed"}
	a := &app{screen: screen, backend: &backend{}, board: board{
		Name: "Demo", Mode: "manual", Summary: testProjectUsage(),
		Topics: []topic{
			{ID: "main", Name: "Main", Sessions: []session{{ID: "main", Role: "main", State: "running"}}},
			{ID: "c1", Name: "拼接", Sessions: []session{s}},
		},
	}, selected: 1, member: 0}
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
	got := draw()
	if strings.Contains(got, "M 总控") || strings.Contains(got, "Main 总控") {
		t.Fatalf("retired Main control label still visible: %s", got)
	}
	var top *hit
	for i := range a.hits {
		if a.hits[i].y == 0 && a.hits[i].w > 0 {
			top = &a.hits[i]
			break
		}
	}
	if top == nil {
		t.Fatal("top-right token badge is not clickable")
	}
	a.mouse(tcell.NewEventMouse(top.x+1, 0, tcell.Button1, 0))
	if a.tokenMenu == nil {
		t.Fatal("token popup did not open")
	}
	got = draw()
	for _, want := range []string{
		"项目用量", "Demo", "总 Token", "1,500,000", "模型请求",
		"1,200,000", "300,000", "缓存命中率", "75.0%", "缓存未命中",
		"Main", "Command", "Solver", "40.0%", "工具调用  20", "失败 2", "中断 1",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("project token popup missing %q: %s", want, got)
		}
	}
	for _, unwanted := range []string{"最近请求", "最近时间", "会话 Token 明细", "切换会话", "×", "Esc / Enter", "高频工具"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("retired session detail %q still visible: %s", unwanted, got)
		}
	}
	a.key(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	if a.tokenMenu != nil {
		t.Fatal("Escape did not close token popup")
	}
	for _, key := range "kK" {
		a.key(tcell.NewEventKey(tcell.KeyRune, key, 0))
		if a.tokenMenu == nil || a.selected != 1 {
			t.Fatalf("%c did not open token popup in place", key)
		}
		a.key(tcell.NewEventKey(tcell.KeyRune, key, 0))
		if a.tokenMenu != nil {
			t.Fatalf("%c did not close token popup", key)
		}
	}

	// Project-level summary must open even from a challenge overview where no
	// concrete session is selected, and remain readable at 72x20.
	a.selected, a.member = 1, -1
	screen.SetSize(72, 20)
	got = draw()
	top = nil
	for i := range a.hits {
		if a.hits[i].y == 0 && a.hits[i].w > 0 {
			top = &a.hits[i]
			break
		}
	}
	if top == nil {
		t.Fatal("top-right token badge missing at 72x20")
	}
	a.mouse(tcell.NewEventMouse(top.x+1, 0, tcell.Button1, 0))
	if a.tokenMenu == nil {
		t.Fatal("project token popup did not open from overview")
	}
	got = draw()
	for _, want := range []string{
		"项目用量", "1,500,000", "缓存命中率", "75.0%", "工具调用  20", "中断 1",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("72x20 project summary missing %q: %s", want, got)
		}
	}
	a.mouse(tcell.NewEventMouse(0, 0, tcell.Button1, 0))
	if a.tokenMenu != nil {
		t.Fatal("outside click did not dismiss usage")
	}
	a.board.Summary = runtime.SummarizeSessions(map[string]runtime.SessionTokens{
		"main": {Role: "main", Total: 110500},
	})
	a.openTokens()
	got = draw()
	if !strings.Contains(got, "110.5K") || !strings.Contains(got, "110,500") ||
		strings.Contains(got, "缓存命中率") || strings.Contains(got, "工具调用  0") || a.tokenMenu.h > 7 {
		t.Fatal("Main-only totals should match the badge without empty sections", got)
	}
}
