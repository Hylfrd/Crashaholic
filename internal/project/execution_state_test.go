package project

import (
	"database/sql"
	"errors"
	"testing"
)

func TestEnvironmentSlotIsIndependentOfSourceVersion(t *testing.T) {
	p, err := Create(t.TempDir(), "slots", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, _, err := p.Import(Input{Name: "remote", Source: "manual", Description: "original"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.EnvironmentSlot(c.ID, "primary"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing slot error=%v", err)
	}
	first, changed, err := p.SetEnvironmentSlot(c.ID, "primary", "ready", "tcp", "host-a:1", "first", "user")
	if err != nil || !changed || first.Revision != 1 {
		t.Fatalf("first=%+v changed=%v err=%v", first, changed, err)
	}
	same, changed, err := p.SetEnvironmentSlot(c.ID, "primary", "ready", "tcp", "host-a:1", "first", "user")
	if err != nil || changed || same.Revision != 1 {
		t.Fatalf("idempotent=%+v changed=%v err=%v", same, changed, err)
	}
	second, changed, err := p.SetEnvironmentSlot(c.ID, "primary", "ready", "tcp", "host-b:2", "reset", "user")
	if err != nil || !changed || second.Revision != 2 {
		t.Fatalf("second=%+v changed=%v err=%v", second, changed, err)
	}
	updated, err := p.Challenge(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != c.Version {
		t.Fatalf("environment changed source version: got %d want %d", updated.Version, c.Version)
	}
	got, err := p.EnvironmentSlot(c.ID, "primary")
	if err != nil || got.Connection != "host-b:2" || got.Revision != 2 {
		t.Fatalf("slot=%+v err=%v", got, err)
	}
}

func TestCommandCheckpointIsOwnedByCommandSession(t *testing.T) {
	p, err := Create(t.TempDir(), "checkpoints", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, _, err := p.Import(Input{Name: "task", Source: "manual", Description: "solve"})
	if err != nil {
		t.Fatal(err)
	}
	triage, err := p.NewSession(c.ID, p.Info.MainID, "triage")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.SaveCommandCheckpoint(triage.ID, "not allowed"); err == nil {
		t.Fatal("triage saved a Command checkpoint")
	}
	command, err := p.NewSession(c.ID, triage.ID, "command")
	if err != nil {
		t.Fatal(err)
	}
	first, err := p.SaveCommandCheckpoint(command.ID, "facts, work, next")
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.SaveCommandCheckpoint(command.ID, "progress")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID {
		t.Fatal("checkpoint revisions were not immutable")
	}
	latest, err := p.LatestCommandCheckpoint(c.ID)
	if err != nil || latest.ID != second.ID || latest.Content != "progress" || latest.SessionID != command.ID {
		t.Fatalf("latest=%+v err=%v", latest, err)
	}
	all, err := p.CommandCheckpoints(c.ID, 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("checkpoints=%+v err=%v", all, err)
	}
	summary, err := p.CommandCheckpointSummary(c.ID)
	if err != nil || summary.Count != 2 || summary.LatestID != second.ID ||
		summary.CommandSessionID != command.ID || summary.CreatedMS != second.CreatedMS {
		t.Fatalf("checkpoint summary=%+v err=%v", summary, err)
	}
	got, err := p.CommandCheckpoint(first.ID, c.ID)
	if err != nil || got.Content != "facts, work, next" {
		t.Fatalf("checkpoint=%+v err=%v", got, err)
	}
}

func TestSolverAssignmentModeAndState(t *testing.T) {
	p, err := Create(t.TempDir(), "assignments", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, _, err := p.Import(Input{Name: "task", Source: "manual", Description: "solve"})
	if err != nil {
		t.Fatal(err)
	}
	triage, err := p.NewSession(c.ID, p.Info.MainID, "triage")
	if err != nil {
		t.Fatal(err)
	}
	command, err := p.NewSession(c.ID, triage.ID, "command")
	if err != nil {
		t.Fatal(err)
	}
	solver, err := p.NewSession(c.ID, command.ID, "solver")
	if err != nil {
		t.Fatal(err)
	}
	a, err := p.CreateSolverAssignment(c.ID, solver.ID, command.ID, c.Version, "exclusive")
	if err != nil {
		t.Fatal(err)
	}
	if a.Mode != "exclusive" || a.State != "queued" {
		t.Fatalf("assignment=%+v", a)
	}
	all, err := p.SolverAssignments(c.ID)
	if err != nil || len(all) != 1 || all[0].ID != a.ID || all[0].Mode != "exclusive" {
		t.Fatalf("assignments=%+v err=%v", all, err)
	}
	yes, err := p.HasQueuedExclusiveAssignment(c.ID)
	if err != nil || !yes {
		t.Fatalf("queued exclusive=%v err=%v", yes, err)
	}
	if err := p.SetSolverAssignmentState(solver.ID, "running"); err != nil {
		t.Fatal(err)
	}
	got, err := p.SolverAssignmentBySession(solver.ID)
	if err != nil || got.State != "running" {
		t.Fatalf("assignment=%+v err=%v", got, err)
	}
	if err := p.SetSolverAssignmentState(solver.ID, "completed"); err != nil {
		t.Fatal(err)
	}
	yes, err = p.HasQueuedExclusiveAssignment(c.ID)
	if err != nil || yes {
		t.Fatalf("completed exclusive still active=%v err=%v", yes, err)
	}
}
