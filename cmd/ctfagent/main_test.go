package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

// The CLI must work before a model has been configured. User input survives
// closing the application, and adding a hint never replaces the original file.
func TestManualCLIReopen(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "附件.txt")
	if err = os.WriteFile(file, []byte("original bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(root, "本地比赛", "manual")
	if err != nil {
		t.Fatal(err)
	}
	initial := p.Info.MainID
	first, err := rt.Open(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	var input, output bytes.Buffer
	enc := json.NewEncoder(&input)
	enc.Encode(map[string]any{"op": "import", "name": "题目 1", "files": []string{file}, "description": "offline"})
	enc.Encode(map[string]any{"op": "message", "message": "test Main"})
	enc.Encode(map[string]any{"op": "close"})
	err = serve(t.Context(), first, &input, json.NewEncoder(&output))
	first.Close()
	if err != nil || strings.Contains(output.String(), "\"error\"") {
		t.Fatal(err, output.String())
	}
	cs, err := p.Challenges()
	if err != nil || len(cs) != 1 {
		t.Fatal(err, cs)
	}
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = project.Open(root, "本地比赛")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if initial != p.Info.MainID {
		t.Fatal("Main changed on reopen")
	}
	r, err := rt.Open(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = handle(t.Context(), r, command{Op: "import", Challenge: cs[0].ID, Hints: []string{"hint"}})
	if err != nil {
		t.Fatal(err)
	}
	in, err := p.Input(cs[0].ID)
	if err != nil || len(in.Hints) != 1 || string(in.Attachments["附件.txt"]) != "original bytes" {
		t.Fatal(err, in)
	}
	var queued int
	if err = p.DB.QueryRow("SELECT count(*) FROM turns WHERE status='queued'").Scan(&queued); err != nil || queued != 2 {
		t.Fatal(err, queued)
	}
	if _, err := r.Inbox(0); err != nil {
		t.Fatal(err)
	}
}
