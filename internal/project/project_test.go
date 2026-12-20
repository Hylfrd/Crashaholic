package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (string, *Project) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "本地 数据#%")
	p, err := Create(root, "project1", "manual")
	check(t, err)
	t.Cleanup(func() { _ = p.Close() })
	return root, p
}

func TestOpenReusesMainAndLocksProject(t *testing.T) {
	root, p := setup(t)
	first, err := p.Session(p.Info.MainID)
	check(t, err)
	if first.TranscriptDir != filepath.Join(p.Dir, "session") || first.Role != "main" {
		t.Fatal(first)
	}
	_, err = os.Stat(filepath.Join(first.TranscriptDir, first.ID+".jsonl"))
	check(t, err)
	if _, err = Open(root, p.Info.ID); !errors.Is(err, ErrBusy) {
		t.Fatalf("duplicate open: %v", err)
	}
	check(t, p.Close())
	other, err := Open(root, p.Info.Name)
	check(t, err)
	defer other.Close()
	if other.Info.MainID != first.ID {
		t.Fatal("main identity changed")
	}
}

func TestSnapshotAndParallelWork(t *testing.T) {
	_, p := setup(t)
	in := Input{Name: "测试", Source: "fixture", ExternalID: "A", Description: "first", Attachments: map[string][]byte{"file.bin": {1, 2, 3}}, Hints: []string{"h1", "h2"}}
	c, newVersion, err := p.Import(in)
	check(t, err)
	if !newVersion || c.Version != 1 || filepath.Base(c.Dir) != "测试" {
		t.Fatal(c)
	}
	c2, newVersion, err := p.Import(in)
	check(t, err)
	if c2 != c || newVersion {
		t.Fatal("repeated import changed snapshot")
	}
	a, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	b, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	if a.ID == b.ID || a.WorkDir == b.WorkDir || a.TranscriptDir != b.TranscriptDir || filepath.Base(b.TranscriptDir) != filepath.Base(c.Dir) {
		t.Fatal("session paths conflict")
	}
	check(t, os.WriteFile(filepath.Join(a.WorkDir, "out.txt"), []byte("A"), 0600))
	check(t, os.WriteFile(filepath.Join(b.WorkDir, "out.txt"), []byte("B"), 0600))
	shared, err := p.Publish(a.ID, "out.txt")
	check(t, err)
	check(t, os.WriteFile(filepath.Join(a.WorkDir, "out.txt"), []byte("revised"), 0600))
	data, err := os.ReadFile(filepath.Join(b.SharedDir, shared))
	check(t, err)
	if string(data) != "A" {
		t.Fatal("shared file changed")
	}
	if _, err = p.Publish(a.ID, "../"+b.ID+"/out.txt"); err == nil {
		t.Fatal("escaped own workspace")
	}
	in, err = p.Input(c.ID)
	check(t, err)
	in.Name = "renamed"
	in.Hints = append(in.Hints, "third")
	in.Description = "second"
	c2, changed, err := p.Import(in)
	check(t, err)
	if !changed || c2.Version != 2 || c2.Dir != c.Dir || c2.ID != c.ID {
		t.Fatal(c2)
	}
	a, err = p.Session(a.ID)
	check(t, err)
	if a.SourceDir != c.SourceDir {
		t.Fatal("old session was silently moved")
	}
	data, err = os.ReadFile(filepath.Join(a.SourceDir, "description.md"))
	check(t, err)
	if string(data) != "first" {
		t.Fatal("old source overwritten")
	}
	a, err = p.RefreshSource(a.ID)
	check(t, err)
	if a.SourceDir != c2.SourceDir {
		t.Fatal("refresh ignored")
	}
	in.ID = ""
	in.ExternalID = "B"
	in.Name = "测试"
	dup, _, err := p.Import(in)
	check(t, err)
	if dup.Dir == c.Dir || dup.ID == c.ID {
		t.Fatal("distinct source ID reused a challenge")
	}
	if _, err = p.NewSession(dup.ID, b.ID, "solver"); err == nil {
		t.Fatal("cross-topic parent accepted")
	}
}

func TestConcurrentFlagAndReceiptRecovery(t *testing.T) {
	root, p := setup(t)
	c, _, err := p.Import(Input{Name: "fixture"})
	check(t, err)
	var group sync.WaitGroup
	for range 2 {
		s, err := p.NewSession(c.ID, "", "solver")
		check(t, err)
		group.Go(func() {
			if _, _, err := p.ReportFlag(s.ID, "sample"); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	flags, err := p.Flags()
	check(t, err)
	if len(flags) != 1 {
		t.Fatal(flags)
	}
	events, err := p.Events(0)
	check(t, err)
	found := 0
	for _, e := range events {
		if e.Kind == "flag_found" {
			found++
		}
	}
	var sources int
	check(t, p.DB.QueryRow("SELECT COUNT(*) FROM flag_sources").Scan(&sources))
	if found != 1 || sources != 2 {
		t.Fatal(found, sources)
	}
	w, err := p.NewSession(c.ID, "", "writeup")
	check(t, err)
	check(t, p.PublishWriteup(w.ID, "# First"))
	check(t, p.PublishWriteup(w.ID, "# Second"))
	body, err := os.ReadFile(filepath.Join(c.Dir, "writeup.md"))
	check(t, err)
	if string(body) != "# Second" {
		t.Fatal("writeup update not published")
	}
	check(t, p.SetFlagStatus(flags[0].ID, "SUBMITTING", ""))
	check(t, p.Close())
	q, err := Open(root, p.Info.Name)
	check(t, err)
	defer q.Close()
	flags, err = q.Flags()
	check(t, err)
	if flags[0].Status != "UNKNOWN" {
		t.Fatal("unacknowledged submission replayable")
	}
	if q.SetFlagStatus(flags[0].ID, "SUBMITTING", "") == nil {
		t.Fatal("duplicate submit")
	}
	check(t, q.SetFlagStatus(flags[0].ID, "ACCEPTED", "receipt"))
}

func TestRejectUnsafeFiles(t *testing.T) {
	_, p := setup(t)
	for _, file := range []string{"../file", "x\\y", "nul.txt", "sample:stream", ".", "file. ", "../CON", ""} {
		_, _, err := p.Import(Input{Name: "sample", Attachments: map[string][]byte{file: {1}}})
		if err == nil {
			t.Fatalf("invalid filename accepted: %q", file)
		}
	}
	all, err := p.Challenges()
	check(t, err)
	if len(all) != 0 {
		t.Fatal("partial imports")
	}
	for _, sub := range []string{"conversation", "session"} {
		items, err := os.ReadDir(filepath.Join(p.Dir, sub))
		check(t, err)
		for _, item := range items {
			if strings.HasPrefix(item.Name(), "sample") {
				t.Fatal("failed input reserved a directory", item.Name())
			}
		}
	}
	c, _, err := p.Import(Input{Name: "../name"})
	check(t, err)
	if !strings.HasPrefix(c.Dir, filepath.Join(p.Dir, "conversation")+string(filepath.Separator)) {
		t.Fatal(c.Dir)
	}
}

func TestSourceIntegrityAndWriteupVersion(t *testing.T) {
	_, p := setup(t)
	c, _, err := p.Import(Input{Name: "sample", Attachments: map[string][]byte{"empty": nil}})
	check(t, err)
	w, err := p.NewSession(c.ID, "", "writeup")
	check(t, err)
	in, err := p.Input(c.ID)
	check(t, err)
	in.Description = "corrected"
	newer, _, err := p.Import(in)
	check(t, err)
	if p.PublishWriteup(w.ID, "outdated") == nil {
		t.Fatal("published obsolete report")
	}
	if _, err = os.Stat(filepath.Join(c.Dir, "writeup.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("obsolete report became visible", err)
	}
	check(t, os.WriteFile(filepath.Join(newer.SourceDir, "description.md"), []byte("outside edit"), 0600))
	if _, err = p.Input(c.ID); err == nil {
		t.Fatal("silent modification of original files")
	}
}

func TestIndependentReviews(t *testing.T) {
	_, p := setup(t)
	c, _, err := p.Import(Input{Name: "sample"})
	check(t, err)
	s, err := p.NewSession(c.ID, "", "solver")
	check(t, err)
	f, _, err := p.ReportFlag(s.ID, "candidate")
	check(t, err)
	check(t, p.SetFlagStatus(f.ID, "DELIVERED", "first"))
	check(t, p.SetFlagStatus(f.ID, "DELIVERED", "second"))
	flags, err := p.Flags()
	check(t, err)
	if len(flags) != 1 || flags[0].Receipt != "first" {
		t.Fatal("duplicate receipt replaced original")
	}
	check(t, p.SetFlagStatus(f.ID, "ACCEPTED", "confirmed"))
	if p.SetFlagStatus(f.ID, "SUBMITTING", "") == nil {
		t.Fatal("resubmitted accepted flag")
	}
}
