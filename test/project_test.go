package test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Autumn-27/artex/internal/project"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSolverWorkspacesAndSourceRevisions(t *testing.T) {
	p, err := project.Create(t.TempDir(), "local", "manual")
	check(t, err)
	defer p.Close()
	input := project.Input{Name: "材料", Source: "fixture", ExternalID: "A", Description: "first"}
	c, _, err := p.Import(input)
	check(t, err)
	a, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	b, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	if a.ID == b.ID || a.TranscriptDir != b.TranscriptDir {
		t.Fatal("expected separate sessions under the same challenge")
	}
	check(t, os.WriteFile(filepath.Join(a.WorkDir, "out.txt"), []byte("A"), 0600))
	check(t, os.WriteFile(filepath.Join(b.WorkDir, "out.txt"), []byte("B"), 0600))
	if _, err := p.Publish(a.ID, "../"+b.ID+"/out.txt"); err == nil {
		t.Fatal("published another solver's private file")
	}
	shared, err := p.Publish(a.ID, "out.txt")
	check(t, err)
	check(t, os.WriteFile(filepath.Join(a.WorkDir, "out.txt"), []byte("revised"), 0600))
	data, err := os.ReadFile(filepath.Join(b.SharedDir, shared))
	check(t, err)
	if string(data) != "A" {
		t.Fatalf("shared snapshot was overwritten: %q", data)
	}

	input.Description = "second"
	next, changed, err := p.Import(input)
	check(t, err)
	if !changed || next.ID != c.ID || next.Version != c.Version+1 {
		t.Fatal("update did not create a new revision of the same challenge")
	}
	a, err = p.Session(a.ID)
	check(t, err)
	data, err = os.ReadFile(filepath.Join(a.SourceDir, "description.md"))
	check(t, err)
	if string(data) != "first" {
		t.Fatal("an active solver lost its original source")
	}
	a, err = p.RefreshSource(a.ID)
	check(t, err)
	if a.SourceDir != next.SourceDir {
		t.Fatal("explicit source refresh failed")
	}
}

func TestReopenAfterInterruptedSubmission(t *testing.T) {
	root := filepath.Join(t.TempDir(), "本地 数据#%")
	p, err := project.Create(root, "contest", "auto")
	check(t, err)
	defer p.Close()
	if other, err := project.Open(root, p.Info.ID); !errors.Is(err, project.ErrBusy) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("duplicate open: %v", err)
	}
	c, _, err := p.Import(project.Input{Name: "example"})
	check(t, err)
	s, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	f, _, err := p.ReportFlag(s.ID, "sample")
	check(t, err)
	check(t, p.SetFlagStatus(f.ID, "SUBMITTING", ""))
	check(t, p.Close())

	q, err := project.Open(root, p.Info.Name)
	check(t, err)
	defer q.Close()
	if q.Info.MainID != p.Info.MainID {
		t.Fatal("main identity changed on reopen")
	}
	flags, err := q.Flags()
	check(t, err)
	if len(flags) != 1 || flags[0].ID != f.ID || flags[0].Status != "UNKNOWN" {
		t.Fatalf("unexpected recovered submissions: %v", flags)
	}
	if q.SetFlagStatus(f.ID, "SUBMITTING", "") == nil {
		t.Fatal("submission replay permitted without a receipt")
	}
	check(t, q.SetFlagStatus(f.ID, "ACCEPTED", "receipt"))
}
