package test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/project"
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

func TestDeleteOnlySelectedClosedProject(t *testing.T) {
	root := t.TempDir()
	p, err := project.Create(root, "项目 A", "manual")
	check(t, err)
	defer p.Close()
	other, err := project.Create(root, "项目 A2", "auto")
	check(t, err)
	defer other.Close()
	c, _, err := p.Import(project.Input{Name: "example", Attachments: map[string][]byte{"a.txt": []byte("file")}})
	check(t, err)
	check(t, os.WriteFile(filepath.Join(c.Dir, "writeup.md"), []byte("report"), 0600))
	selected := p.Info
	if err := project.Delete(root, selected); !errors.Is(err, project.ErrBusy) {
		t.Fatalf("open project: %v", err)
	}
	check(t, p.Close())
	check(t, project.Delete(root, selected))
	if _, err = os.Stat(selected.Dir); !os.IsNotExist(err) {
		t.Fatal("project data left behind")
	}
	replacement, err := project.Create(root, selected.Name, "manual")
	check(t, err)
	check(t, replacement.Close())
	if project.Delete(root, selected) == nil {
		t.Fatal("stale selection removed replacement")
	}
	list, err := project.List(root)
	check(t, err)
	if len(list) != 2 {
		t.Fatal("unexpected remaining projects", list)
	}
}

func TestMultipleCandidatesUntilResolved(t *testing.T) {
	for _, mode := range []string{"manual", "auto"} {
		t.Run(mode, func(t *testing.T) {
			p, err := project.Create(t.TempDir(), "multiple-"+mode, mode)
			check(t, err)
			defer p.Close()
			c, _, err := p.Import(project.Input{Name: "sample"})
			check(t, err)
			a, err := p.NewSession(c.ID, "", "solver")
			check(t, err)
			b, err := p.NewSession(c.ID, "", "solver")
			check(t, err)
			first, fresh, err := p.ReportFlag(a.ID, "first")
			if err != nil || !fresh {
				t.Fatalf("first report fresh=%v err=%v", fresh, err)
			}
			check(t, p.SetFlagStatus(first.ID, "SUBMITTING", ""))
			check(t, p.SetFlagStatus(first.ID, "UNKNOWN", "connection lost"))
			// A pending value does not block different candidates.
			second, fresh, err := p.ReportFlag(b.ID, "second")
			if err != nil || !fresh {
				t.Fatalf("second report fresh=%v err=%v", fresh, err)
			}
			check(t, p.SetFlagStatus(first.ID, "REJECTED", "wrong"))
			current, err := p.CurrentFlagsFor(c.ID)
			check(t, err)
			if len(current) != 2 {
				t.Fatalf("current flags=%v", current)
			}
			next, fresh, err := p.ReportFlag(a.ID, "third")
			if err != nil || !fresh || next.ID == first.ID {
				t.Fatalf("third report=%+v fresh=%v err=%v", next, fresh, err)
			}
			old, fresh, err := p.ReportFlag(b.ID, first.Value)
			check(t, err)
			if fresh || old.ID != first.ID || old.Status != "REJECTED" {
				t.Fatalf("repeated rejected candidate=%+v fresh=%v", old, fresh)
			}
			check(t, p.SetFlagStatus(second.ID, "ACCEPTED", "ok"))
			afterAccept, fresh, err := p.ReportFlag(b.ID, "fourth")
			if err != nil || !fresh || afterAccept.ID == second.ID {
				t.Fatalf("candidate after accepted=%+v fresh=%v err=%v", afterAccept, fresh, err)
			}
			check(t, p.SetFlagStatus(next.ID, "ACCEPTED", "ok"))
			count, err := p.AcceptedFlagCount(c.ID, c.Version)
			if err != nil || count != 2 {
				t.Fatalf("accepted=%d err=%v", count, err)
			}
			current, err = p.CurrentFlagsFor(c.ID)
			check(t, err)
			history, err := p.Flags()
			check(t, err)
			if len(current) != 4 || len(history) != 4 {
				t.Fatalf("current=%v history=%v", current, history)
			}
		})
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

func TestReviewRevisionAndPendingReceipt(t *testing.T) {
	root := t.TempDir()
	p, err := project.Create(root, "versions", "auto")
	check(t, err)
	defer p.Close()
	c, _, err := p.Import(project.Input{Name: "sheet"})
	check(t, err)
	s, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	f, _, err := p.ReportFlag(s.ID, "original")
	check(t, err)
	check(t, p.SetFlagStatus(f.ID, "SUBMITTING", ""))
	_, _, err = p.Import(project.Input{ID: c.ID, Name: c.Name, Description: "v2"})
	check(t, err)
	if _, _, err = p.ReportFlag(s.ID, "late"); err == nil {
		t.Fatal("late report accepted")
	}
	check(t, p.Close())
	q, err := project.Open(root, "versions")
	check(t, err)
	defer q.Close()
	current, err := q.CurrentFlags()
	check(t, err)
	queue, err := q.DeliveryFlags()
	check(t, err)
	if len(current) != 0 || len(queue) != 1 || queue[0].ID != f.ID || queue[0].Status != "UNKNOWN" {
		t.Fatal(current, queue)
	}
	if q.SetFlagStatus(f.ID, "SUBMITTING", "") == nil {
		t.Fatal("retried old submission")
	}
	check(t, q.SetFlagStatus(f.ID, "ACCEPTED", "late receipt"))
	history, err := q.Flags()
	check(t, err)
	current, err = q.CurrentFlags()
	check(t, err)
	if len(history) != 1 || history[0].Receipt != "late receipt" || len(current) != 0 {
		t.Fatal("old verdict changed v2")
	}
	if _, err = q.NewWriteup(f.ID); err == nil {
		t.Fatal("old candidate triggered new delivery")
	}
}
