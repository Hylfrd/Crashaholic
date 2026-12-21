package test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

func TestExtensionVisibility(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	check(t, err)
	path := filepath.Join(cfg.Root, "SKILL.md")
	check(t, os.WriteFile(path, []byte("---\nname: example\ndescription: test-only example\n---\n\nprivate-example-body"), 0600))
	before, err := cfg.LocalPackage()
	check(t, err)
	pkg := before
	pkg.Skills = []settings.SkillRef{{Path: path, Roles: []string{"solver"}}}
	check(t, cfg.SaveLocal(before, pkg))
	cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
	p, err := project.Create(cfg.Root, "scope", "manual")
	check(t, err)
	defer p.Close()
	turns := make(chan agent.LocalTurn, 4)
	r, err := rt.Open(t.Context(), p, cfg, func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		turns <- turn
		<-ctx.Done()
		return "", ctx.Err()
	})
	check(t, err)
	defer r.Close()
	_, _, err = r.Import(project.Input{Name: "scope", Description: "read example"})
	check(t, err)
	parent := receiveTurn(t, turns)
	for _, v := range parent.Tools {
		if v.Name() == "Skill" {
			t.Fatal("solver-only skill exposed to parent")
		}
	}
	_, err = r.Delegate(parent.ID, "solver", "check scope")
	check(t, err)
	turn := receiveTurn(t, turns)
	for _, v := range turn.Tools {
		if v.Name() != "Skill" {
			continue
		}
		if !strings.Contains(v.Prompt(), "test-only example") || strings.Contains(v.Prompt()+turn.Prompt, "private-example-body") {
			t.Fatal("wrong catalog visibility")
		}
		res, err := v.Call(t.Context(), []byte(`{"name":"example"}`), nil)
		if err != nil || res.IsError || len(res.Extra) == 0 {
			t.Fatalf("skill not loaded: %v", err)
		}
		return
	}
	t.Fatal("missing skill")
}

func TestBrokenLocalSkillDoesNotHideOtherTools(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	check(t, err)
	path := filepath.Join(cfg.Root, "SKILL.md")
	check(t, os.WriteFile(path, []byte("---\nname: doc\ndescription: document\n---\nbody"), 0600))
	before, err := cfg.LocalPackage()
	check(t, err)
	pkg := before
	pkg.Skills = []settings.SkillRef{{Path: path, Roles: []string{"solver"}}}
	pkg.Capabilities = []settings.Capability{{ID: "base", Commands: []string{"cat"}, Summary: "text", Roles: []string{"solver"}}}
	check(t, cfg.SaveLocal(before, pkg))
	check(t, os.Remove(path))
	rows := cfg.Bundles()
	if len(rows) != 1 || len(rows[0].Entries) != 2 || rows[0].Entries[1].Problem == "" {
		t.Fatal("failed to isolate missing entry")
	}
	next := rows[0].Package
	next.Skills = nil
	check(t, cfg.SaveLocal(rows[0].Package, next))
	if len(cfg.Bundles()[0].Entries) != 1 {
		t.Fatal("repair damaged unrelated command")
	}
}
