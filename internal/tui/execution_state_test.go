package tui

import (
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/gdamore/tcell/v2"
)

func routeFixture() topic {
	return topic{
		ID:          "challenge",
		Name:        "route",
		Environment: &project.EnvironmentSlot{Slot: "primary", Revision: 2, State: "ready"},
		Checkpoint:  project.CommandCheckpointSummary{Count: 3, CommandSessionID: "command"},
		Parents: map[string]string{
			"triage": "main", "command": "triage", "solver-p": "command",
			"solver-e": "command", "writeup": "command",
		},
		Results: map[string]string{},
		Sessions: []session{
			{ID: "triage", Role: "triage", State: "completed"},
			{ID: "command", Role: "command", State: "completed"},
			{ID: "solver-p", Role: "solver", State: "completed", ExecutionMode: "parallel"},
			{ID: "solver-e", Role: "solver", State: "completed", ExecutionMode: "exclusive"},
			{ID: "writeup", Role: "writeup", State: "completed"},
		},
	}
}

func drawRoute(t *testing.T, graphView bool) string {
	t.Helper()
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(screen.Fini)
	screen.SetSize(140, 48)
	a := app{screen: screen}
	topic := routeFixture()
	list := branches(topic)
	if graphView {
		if !a.graph(topic, list, 0, 0, 140, 46) {
			t.Fatal("graph view did not fit")
		}
	} else {
		a.tree(topic, list, 0, 0, 140, 46, true)
	}
	w, h := screen.Size()
	var out strings.Builder
	for y := 0; y < h; y++ {
		for x := 0; x < w; {
			r, _, _, width := screen.GetContent(x, y)
			out.WriteRune(r)
			x += max(1, width)
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func TestRouteTagsStayInsideExistingViews(t *testing.T) {
	for _, tc := range []struct {
		name, marker string
		graph        bool
	}{
		{name: "tree", marker: "├──"},
		{name: "graph", marker: "╭", graph: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := drawRoute(t, tc.graph)
			if !strings.Contains(got, tc.marker) {
				t.Fatalf("did not render %s view:\n%s", tc.name, got)
			}
			for _, want := range []string{"env2", "CP", "并行", "独占"} {
				if !strings.Contains(got, want) {
					t.Fatalf("%s view missing %q:\n%s", tc.name, want, got)
				}
			}
			for _, unwanted := range []string{"执行方式", "Checkpoint 3", "环境 primary", "[独占]", "CP3"} {
				if strings.Contains(got, unwanted) {
					t.Fatalf("%s view still contains extra text %q:\n%s", tc.name, unwanted, got)
				}
			}
		})
	}
}
