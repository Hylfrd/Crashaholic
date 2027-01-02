package tui

import "testing"

func refreshTestBoard() board {
	return board{Topics: []topic{
		{ID: "main", Name: "Main", Sessions: []session{{ID: "main", Role: "main"}}},
		{ID: "a-01", Sessions: []session{{ID: "triage-1", Role: "triage"}}},
		{ID: "a-08", Sessions: []session{{ID: "solver-8", Role: "solver"}}},
	}}
}

func TestApplyRefreshKeepsNavigationThatHappenedWhileLoading(t *testing.T) {
	b := &backend{}
	a := &app{
		backend: b, board: refreshTestBoard(), selected: 0, member: 0,
		lines:    []line{{Label: "Main", Text: "current main history"}},
		progress: turnProgress{id: 11},
	}
	// This result was captured before the user pressed Up to Main.
	stale := refreshData{
		backend: b, board: refreshTestBoard(), selected: 2, member: 0,
		sessionID: "solver-8", lines: []line{{Label: "Solver", Text: "stale solver history"}},
		progress: turnProgress{id: 22},
	}
	a.applyRefresh(stale)
	if a.selected != 0 || a.member != 0 {
		t.Fatalf("stale refresh moved selection to %d/%d, want Main", a.selected, a.member)
	}
	if len(a.lines) != 1 || a.lines[0].Text != "current main history" || a.progress.id != 11 {
		t.Fatalf("stale refresh replaced current history: lines=%+v progress=%+v", a.lines, a.progress)
	}
}

func TestApplyRefreshUpdatesHistoryWhenSelectionDidNotMove(t *testing.T) {
	b := &backend{}
	a := &app{backend: b, board: refreshTestBoard(), selected: 2, member: 0}
	fresh := refreshData{
		backend: b, board: refreshTestBoard(), selected: 2, member: 0,
		sessionID: "solver-8", lines: []line{{Label: "Solver", Text: "fresh solver history"}},
		progress: turnProgress{id: 33},
	}
	a.applyRefresh(fresh)
	if a.selected != 2 || a.member != 0 {
		t.Fatalf("selection changed to %d/%d", a.selected, a.member)
	}
	if len(a.lines) != 1 || a.lines[0].Text != "fresh solver history" || a.progress.id != 33 {
		t.Fatalf("fresh history was not applied: lines=%+v progress=%+v", a.lines, a.progress)
	}
}

func TestApplyRefreshPreservesCurrentTopicOverview(t *testing.T) {
	b := &backend{}
	a := &app{backend: b, board: refreshTestBoard(), selected: 1, member: -1}
	stale := refreshData{
		backend: b, board: refreshTestBoard(), selected: 2, member: 0,
		sessionID: "solver-8", lines: []line{{Label: "Solver", Text: "stale"}},
	}
	a.applyRefresh(stale)
	if a.selected != 1 || a.member != -1 {
		t.Fatalf("overview selection moved to %d/%d", a.selected, a.member)
	}
	if len(a.lines) != 0 {
		t.Fatalf("stale history shown on overview: %+v", a.lines)
	}
}

func TestApplyRefreshInitializesMainOnFirstLoad(t *testing.T) {
	b := &backend{}
	a := &app{backend: b}
	first := refreshData{
		backend: b, board: refreshTestBoard(), selected: 0, member: 0,
		sessionID: "main", lines: []line{{Label: "Main", Text: "first history"}},
	}
	a.applyRefresh(first)
	if a.selected != 0 || a.member != 0 || len(a.lines) != 1 || a.lines[0].Text != "first history" {
		t.Fatalf("initial refresh failed: selected=%d/%d lines=%+v", a.selected, a.member, a.lines)
	}
}
