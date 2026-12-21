package test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
	"github.com/Autumn-27/norma/tool"
)

func TestMainSourceUpdates(t *testing.T) {
	starts := make(chan agent.LocalTurn, 10)
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		starts <- v
		<-ctx.Done()
		return "", ctx.Err()
	})
	c, _, err := r.Import(project.Input{Source: "manual", Name: "demo", Description: "original", Attachments: map[string][]byte{"note.txt": []byte("first")}, Hints: []string{"one"}})
	check(t, err)
	triage := receiveTurn(t, starts)
	for _, f := range triage.Tools {
		if f.Name() == "conversation_update" || f.Name() == "conversation_create" {
			t.Fatal("material edit exposed to triage")
		}
	}
	_, err = r.SendFiles("main", "supplement", []project.Upload{{Name: "note.txt", Data: []byte("second")}, {Name: "extra.txt", Data: []byte("extra")}})
	check(t, err)
	main := receiveTurn(t, starts)
	tools := map[string]tool.CoreTool{}
	for _, f := range main.Tools {
		tools[f.Name()] = f
	}
	if tools["conversation_update"] == nil || tools["conversation_create"] == nil {
		t.Fatal("missing Main tools")
	}
	update := func(wantError bool, a map[string]any) {
		t.Helper()
		a["challenge_id"] = c.ID
		raw, err := json.Marshal(a)
		check(t, err)
		res, err := tools["conversation_update"].Call(t.Context(), raw, nil)
		check(t, err)
		if res.IsError != wantError {
			t.Fatalf("update %v: %s", a, res.Flatten())
		}
	}
	update(true, map[string]any{"upload": "../note.txt", "hint": "not committed"})
	update(true, map[string]any{"upload": "*"})
	update(false, map[string]any{"upload": "extra.txt", "append_description": "supplement", "hint": "two"})
	update(true, map[string]any{"upload": "*", "expected_version": 1})
	in, err := r.P.Input(c.ID)
	check(t, err)
	if in.Description != "original\n\nsupplement" || string(in.Attachments["note.txt"]) != "first" || string(in.Attachments["extra.txt"]) != "extra" || !slices.Equal(in.Hints, []string{"one", "two"}) {
		t.Fatalf("material loss: %+v", in)
	}
	update(false, map[string]any{"upload": "*", "expected_version": 2})
	staged, err := os.ReadDir(filepath.Join(r.P.Dir, ".incoming"))
	check(t, err)
	if len(staged) != 0 {
		t.Fatal("consumed attachments remained staged")
	}
	old, err := os.ReadFile(filepath.Join(c.SourceDir, "attachments", "note.txt"))
	check(t, err)
	if string(old) != "first" {
		t.Fatal("original was changed")
	}
	var wg sync.WaitGroup
	for i, name := range []string{"conversation_update", "conversation_update"} {
		wg.Go(func() {
			raw, _ := json.Marshal(map[string]string{"challenge_id": c.ID, "hint": []string{"three", "four"}[i]})
			result, e := tools[name].Call(t.Context(), raw, nil)
			if e != nil || result.IsError {
				t.Errorf("concurrent update: %v %s", e, result.Flatten())
			}
		})
	}
	wg.Wait()
	in, err = r.P.Input(c.ID)
	check(t, err)
	if len(in.Hints) != 4 || !slices.Contains(in.Hints, "three") || !slices.Contains(in.Hints, "four") || string(in.Attachments["note.txt"]) != "second" {
		t.Fatalf("lost concurrent update: %+v", in)
	}
	var n int
	check(t, r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE status='queued' AND request_key=?", "intake:"+c.ID+":5").Scan(&n))
	if n != 1 {
		t.Fatal("missing latest material dispatch")
	}
}

func TestAutoMainLocalMaterials(t *testing.T) {
	cfg, e := settings.Load(t.TempDir())
	check(t, e)
	cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
	p, e := project.Create(cfg.Root, "fixture", "auto")
	check(t, e)
	defer p.Close()
	turns := make(chan agent.LocalTurn, 1)
	r, e := rt.Open(t.Context(), p, cfg, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		turns <- v
		return "", nil
	})
	check(t, e)
	defer r.Close()
	_, e = r.SendFiles("main", "read", []project.Upload{{Name: "example", Data: []byte("data")}})
	check(t, e)
	seen := map[string]bool{}
	for _, f := range receiveTurn(t, turns).Tools {
		seen[f.Name()] = true
	}
	for _, name := range []string{"conversation_create", "conversation_update", "read_attachment"} {
		if !seen[name] {
			t.Fatalf("missing local tool: %s", name)
		}
	}
	o, e := r.Options()
	check(t, e)
	if !o.Paused {
		t.Fatal("an automatic message must not arm the project")
	}
}
