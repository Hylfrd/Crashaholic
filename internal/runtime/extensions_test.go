package runtime

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestManagedToolChangesApplyOnNextTurn(t *testing.T) {
	c, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := Runtime{Config: c, managed: true}
	session := project.Session{Role: "solver"}
	snapshot := func() agent.LocalTurn {
		var turn agent.LocalTurn
		close := r.attachExtensions(t.Context(), session, &turn, "")
		close()
		return turn
	}
	first := snapshot()
	if strings.Contains(first.Prompt, "tool-review") {
		t.Fatal("unexpected initial guide")
	}
	if err = os.WriteFile(filepath.Join(c.Root, "config", "SKILL.md"), []byte("---\nname: tool-review\ndescription: review text\n---\nRead local text using {{python}}."), 0600); err != nil {
		t.Fatal(err)
	}
	c, err = settings.Update(c, "tools", func(next *settings.Config) error {
		next.Tools.Manuals = []string{"SKILL.md"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, v := range snapshot().Tools {
		if v.Name() == "Skill" {
			found = strings.Contains(v.Prompt(), "tool-review")
		}
	}
	if !found {
		t.Fatal("running project did not pick up manual")
	}
	c, err = settings.Update(c, "tools", func(next *settings.Config) error {
		next.Tools.Manuals = nil
		next.Tools.List = []settings.Tool{{Kind: "Python", Name: "Data", Path: "csv", Guide: "SKILL.md"}, {Kind: "CLI", Name: "media", Path: "ffmpeg", Members: []string{"ffprobe"}}}
		next.Tools.Environment = map[string]string{"python3": filepath.Join(c.Root, "test-bin", "python3")}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		turn := snapshot()
		for _, text := range []string{"Skill=tool-review", c.Tools.Environment["python3"] + " · import csv", "ffmpeg, ffprobe"} {
			if !strings.Contains(turn.Prompt, text) {
				t.Fatal("missing", text, turn.Prompt)
			}
		}
		if strings.Count(turn.Prompt, "Skill=") != 1 {
			t.Fatal("CLI without guide advertised one")
		}
		for _, v := range turn.Tools {
			if v.Name() == "Skill" && strings.Contains(v.Prompt(), "tool-review") {
				t.Fatal("bound guide listed as independent manual")
			}
		}
	}
	_, err = settings.Update(c, "tools", func(next *settings.Config) error { next.Tools.List = nil; return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range snapshot().Tools {
		if v.Name() == "Skill" {
			t.Fatal("deleted entry returned on next turn")
		}
	}
}
