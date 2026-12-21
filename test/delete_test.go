package test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Autumn-27/artex/internal/project"
)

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
