package server

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	actool "github.com/Autumn-27/norma/tool"
)

func names(tools []actool.CoreTool) map[string]actool.CoreTool {
	m := map[string]actool.CoreTool{}
	for _, t := range tools {
		m[t.Name()] = t
	}
	return m
}

// TestWireTools verifies end-to-end against the live dev SQLite: wireTools seeds the
// catalog, ToolResolve keeps list_assets for auto but drops it for solver (not
// bound), and an edited description + injected default flow through.
func TestWireTools(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v) — skipping", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatalf("SQLite unavailable (%v) — skipping", err)
	}
	defer pg.Close()

	wireTools(pg, nil) // nil domainReg: test only covers filter/decoration, not injection
	t.Cleanup(func() { agent.ToolResolve = nil })
	// Prevent interactive-shell Bash decoration: if the auto agent has
	// interactive_shell=true in the DB, ToolResolve would append a note to
	// Bash's description. Disable that for this test so the undecorated
	// pass-through assertion holds regardless of DB state.
	t.Setenv("AGENT_CORE_DISABLE_INTERACTIVE_SHELL", "1")

	// Seeding populated the catalog.
	rf, err := pg.GetTool("list_assets")
	if err != nil || rf == nil {
		t.Fatalf("list_assets not seeded: %v", err)
	}

	// Build a base as the auto does: its domain tools + defaults, resolved for
	// "auto" then for "solver".
	ts := agent.NewToolSet(nil, "")
	base := append(ts.AllDomainTools(), actool.DefaultTools()...)
	ctx := context.Background()

	auto := names(agent.ToolResolve(ctx, "auto", base))
	if _, ok := auto["list_assets"]; !ok {
		t.Error("auto lost list_assets")
	}
	// SDK generic tools aren't seeded → ToolResolve passes them through unchanged
	// (same object, original description — not decorated). No startup prune touches
	// non-catalog rows, so future user-defined custom tools survive too.
	if bash, ok := auto["Bash"]; !ok {
		t.Error("auto lost Bash (should pass through)")
	} else if bash.Description() != actool.NewBash().Description() {
		t.Error("Bash should pass through undecorated, but description changed")
	}
	// solver is not bound to list_assets → resolving a base that contains it drops it.
	solver := names(agent.ToolResolve(ctx, "solver", base))
	if _, ok := solver["list_assets"]; ok {
		t.Error("solver should not get list_assets (not bound)")
	}

	// Edit description + add a default to a scalar param, then confirm the resolved
	// auto tool reflects both. Restore from code default on cleanup.
	t.Cleanup(func() { _ = pg.UpsertToolForce(rf.Key, rf.Description, rf.Schema, mustJSON(rf.Agents)) })
	var schema map[string]any
	_ = json.Unmarshal(rf.Schema, &schema)
	if props, ok := schema["properties"].(map[string]any); ok {
		if conf, ok := props["limit"].(map[string]any); ok {
			conf["default"] = float64(25)
		}
	}
	edited := mustJSON(schema)
	if err := pg.UpdateTool(rf.Key, "EDITED DESC", edited, mustJSON([]string{"auto"}), true); err != nil {
		t.Fatal(err)
	}

	auto2 := names(agent.ToolResolve(ctx, "auto", base))
	got := auto2["list_assets"]
	if got == nil {
		t.Fatal("list_assets missing after edit")
	}
	if got.Description() != "EDITED DESC" {
		t.Errorf("description = %q, want EDITED DESC", got.Description())
	}
	// Default injection: omit limit → handler input should carry the default.
	// We can't run the real handler (nil store), but InputSchema must show the default.
	sc := got.InputSchema()
	props := sc["properties"].(map[string]any)
	conf := props["limit"].(map[string]any)
	if conf["default"] != float64(25) {
		t.Errorf("limit.default = %v, want inferred", conf["default"])
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
