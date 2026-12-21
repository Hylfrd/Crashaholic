package test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Autumn-27/artex/internal/project"
)

func TestSingleCandidateUntilRejection(t *testing.T) {
	p, err := project.Create(t.TempDir(), "single", "auto")
	check(t, err)
	defer p.Close()
	c, _, err := p.Import(project.Input{Name: "sample"})
	check(t, err)
	a, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	b, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	results := make(chan project.Flag, 2)
	for _, s := range []project.Session{a, b} {
		go func() {
			f, _, _ := p.ReportFlag(s.ID, s.ID)
			results <- f
		}()
	}
	first, second := <-results, <-results
	if (first.ID == "") == (second.ID == "") {
		t.Fatalf("expected exactly one current candidate, got %v and %v", first, second)
	}
	if first.ID == "" {
		first = second
	}
	check(t, p.SetFlagStatus(first.ID, "SUBMITTING", ""))
	check(t, p.SetFlagStatus(first.ID, "UNKNOWN", "connection lost"))
	if _, _, err := p.ReportFlag(a.ID, "new"); err == nil {
		t.Fatal("unknown receipt was replaced")
	}
	check(t, p.SetFlagStatus(first.ID, "REJECTED", "wrong"))
	current, err := p.CurrentFlags()
	check(t, err)
	if len(current) != 1 || current[0].Status != "REJECTED" {
		t.Fatalf("missing verdict %v", current)
	}
	next, fresh, err := p.ReportFlag(a.ID, "new")
	check(t, err)
	if !fresh || next.ID == first.ID {
		t.Fatal("no new attempt")
	}
	old, fresh, err := p.ReportFlag(b.ID, first.Value)
	check(t, err)
	if fresh || old.ID != first.ID || old.Status != "REJECTED" {
		t.Fatal("repeated rejected candidate reactivated")
	}
	check(t, p.SetFlagStatus(next.ID, "ACCEPTED", "ok"))
	if _, _, err := p.ReportFlag(b.ID, "third"); err == nil {
		t.Fatal("accepted answer was replaced")
	}
	current, err = p.CurrentFlags()
	check(t, err)
	history, err := p.Flags()
	check(t, err)
	if len(current) != 1 || current[0].ID != next.ID || len(history) != 2 {
		t.Fatalf("current %v history %v", current, history)
	}
}

func TestWriteupOwnershipAndArchives(t *testing.T) {
	root := t.TempDir()
	p, err := project.Create(root, "drafts", "manual")
	check(t, err)
	defer p.Close()
	c, _, err := p.Import(project.Input{Name: "sample"})
	check(t, err)
	s, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	f, _, err := p.ReportFlag(s.ID, "first")
	check(t, err)
	old, err := p.NewWriteup(f.ID)
	check(t, err)
	check(t, p.PublishWriteup(old.ID, "first version"))
	check(t, p.SetFlagStatus(f.ID, "REJECTED", "no"))
	path, err := p.CurrentWriteup(c.ID)
	check(t, err)
	if path != "" {
		t.Fatal("rejected writeup remained visible")
	}
	f, _, err = p.ReportFlag(s.ID, "second")
	check(t, err)
	writer, err := p.NewWriteup(f.ID)
	check(t, err)
	check(t, p.PublishWriteup(writer.ID, "second version"))
	if p.PublishWriteup(old.ID, "late") == nil {
		t.Fatal("old writer overwrote active report")
	}
	_, _, err = p.Import(project.Input{ID: c.ID, Name: "sample", Description: "changed"})
	check(t, err)
	if _, err := os.Stat(filepath.Join(c.Dir, "writeup.md")); !os.IsNotExist(err) {
		t.Fatalf("stale report: %v", err)
	}
	_, err = p.RefreshSource(writer.ID)
	check(t, err)
	if p.PublishWriteup(writer.ID, "late") == nil {
		t.Fatal("source refresh bypassed ownership check")
	}
	if _, err := p.NewWriteup(f.ID); err == nil {
		t.Fatal("unverified previous candidate reused on new revision")
	}
	currentSolver, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	_, _, err = p.ReportFlag(currentSolver.ID, "second")
	check(t, err)
	revised, err := p.NewWriteup(f.ID)
	check(t, err)
	check(t, p.PublishWriteup(revised.ID, "final"))
	check(t, p.Close())
	q, err := project.Open(root, "drafts")
	check(t, err)
	defer q.Close()
	path, err = q.CurrentWriteup(c.ID)
	check(t, err)
	body, err := os.ReadFile(path)
	check(t, err)
	if string(body) != "final" {
		t.Fatalf("current writeup: %q", body)
	}
	files, err := filepath.Glob(filepath.Join(c.Dir, "writeup-*.md"))
	check(t, err)
	if len(files) != 2 {
		t.Fatalf("lost archived versions: %v", files)
	}
}

func TestLegacyWriteupBinding(t *testing.T) {
	root := t.TempDir()
	p, err := project.Create(root, "legacy", "manual")
	check(t, err)
	defer p.Close()
	c, _, err := p.Import(project.Input{Name: "sample"})
	check(t, err)
	s, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	f, _, err := p.ReportFlag(s.ID, "first")
	check(t, err)
	w, err := p.NewWriteup(f.ID)
	check(t, err)
	check(t, p.PublishWriteup(w.ID, "legacy report"))
	// Before bindings existed, only the turn key identified the candidate.
	_, err = p.DB.Exec(`DROP TABLE writeup_sessions;
 DROP VIEW current_flags;
 CREATE TABLE turns (session_id TEXT,request_key TEXT UNIQUE);`)
	check(t, err)
	_, err = p.DB.Exec("INSERT INTO turns VALUES(?,?)", w.ID, "writeup:"+f.ID)
	check(t, err)
	check(t, p.Close())
	q, err := project.Open(root, "legacy")
	check(t, err)
	defer q.Close()
	path, err := q.CurrentWriteup(c.ID)
	check(t, err)
	if path != filepath.Join(c.Dir, "writeup.md") {
		t.Fatalf("legacy report missing after upgrade: %q", path)
	}
}
