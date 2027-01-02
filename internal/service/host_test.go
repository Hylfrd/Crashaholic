package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	autop "github.com/Hylfrd/Crashaholic/internal/auto"
	"github.com/Hylfrd/Crashaholic/internal/project"
	rt "github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestProjectListAndSnapshotCompatibility(t *testing.T) {
	h, err := newHost(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	info, err := h.create("fixture", "auto")
	if err != nil {
		t.Fatal(err)
	}
	unavailable := project.Info{ID: "missing", Dir: "!"}
	h.projects[unavailable.ID] = &resident{info: unavailable, err: os.ErrNotExist}
	var list []project.Info
	if err := h.handleValue(Request{Action: "list"}, &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0] != unavailable || list[1] != info {
		t.Fatalf("project list = %+v", list)
	}
	var status Status
	if err := h.handleValue(Request{Action: "status"}, &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Projects) != 2 || status.Projects[0].Error == "" || status.Projects[1].Auto == nil {
		t.Fatalf("project status = %+v", status)
	}
	for _, omit := range []bool{false, true} {
		var snapshot map[string]json.RawMessage
		if err := h.handleValue(Request{Action: "snapshot", Project: info.ID, OmitAutoStatus: omit}, &snapshot); err != nil {
			t.Fatal(err)
		}
		if _, present := snapshot["auto"]; present == omit || snapshot["project"] == nil || snapshot["summary"] == nil {
			t.Fatalf("omit=%t: unexpected snapshot fields: %v", omit, snapshot)
		}
	}
}

func TestAutomaticPolicyActionsOnlyAffectAutomaticProjects(t *testing.T) {
	root := t.TempDir()
	autoProject, err := project.Create(root, "automatic", "auto")
	if err != nil {
		t.Fatal(err)
	}
	manualProject, err := project.Create(root, "manual", "manual")
	if err != nil {
		t.Fatal(err)
	}
	_ = autoProject.Close()
	_ = manualProject.Close()
	h, err := newHost(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	var policy autop.Policy
	if err := h.handleValue(Request{Project: autoProject.Info.ID, Action: "auto-policy"}, &policy); err != nil {
		t.Fatal(err)
	}
	if policy.MaxActiveChallenges != 5 {
		t.Fatalf("default automatic policy = %+v", policy)
	}
	firstRoundSeconds := int64(15 * 60)
	if _, err := h.handle(Request{Project: autoProject.Info.ID, Action: "auto-configure", AutoMaxChallenges: 3, FirstRoundSeconds: &firstRoundSeconds}); err != nil {
		t.Fatal(err)
	}
	if err := h.handleValue(Request{Project: autoProject.Info.ID, Action: "auto-policy"}, &policy); err != nil {
		t.Fatal(err)
	}
	if policy.MaxActiveChallenges != 3 {
		t.Fatalf("updated automatic policy = %+v", policy)
	}
	var environment rt.EnvironmentPolicySnapshot
	if err := h.handleValue(Request{Project: autoProject.Info.ID, Action: "environment-policy"}, &environment); err != nil {
		t.Fatal(err)
	}
	if environment.FirstRoundSeconds != firstRoundSeconds {
		t.Fatalf("first-round seconds=%d want %d", environment.FirstRoundSeconds, firstRoundSeconds)
	}
	// A legacy auto-configure request without the optional container setting
	// must preserve the two-round policy.
	if _, err := h.handle(Request{Project: autoProject.Info.ID, Action: "auto-configure", AutoMaxChallenges: 4}); err != nil {
		t.Fatal(err)
	}
	if err := h.handleValue(Request{Project: autoProject.Info.ID, Action: "environment-policy"}, &environment); err != nil {
		t.Fatal(err)
	}
	if environment.FirstRoundSeconds != firstRoundSeconds {
		t.Fatalf("legacy auto-configure reset first-round seconds to %d", environment.FirstRoundSeconds)
	}
	onlyFirstRound := int64(10 * 60)
	if _, err := h.handle(Request{Project: autoProject.Info.ID, Action: "auto-configure", FirstRoundSeconds: &onlyFirstRound}); err != nil {
		t.Fatal(err)
	}
	if err := h.handleValue(Request{Project: autoProject.Info.ID, Action: "auto-policy"}, &policy); err != nil {
		t.Fatal(err)
	}
	if policy.MaxActiveChallenges != 4 {
		t.Fatalf("first-round-only update changed auto max to %d", policy.MaxActiveChallenges)
	}
	if err := h.handleValue(Request{Project: autoProject.Info.ID, Action: "environment-policy"}, &environment); err != nil {
		t.Fatal(err)
	}
	if environment.FirstRoundSeconds != onlyFirstRound {
		t.Fatalf("first-round-only update stored %d seconds", environment.FirstRoundSeconds)
	}
	if _, err := h.handle(Request{Project: manualProject.Info.ID, Action: "auto-policy"}); err == nil {
		t.Fatal("manual project exposed automatic policy")
	}
	if _, err := h.handle(Request{Project: manualProject.Info.ID, Action: "auto-configure", AutoMaxChallenges: 2}); err == nil {
		t.Fatal("manual project accepted automatic policy change")
	}
}

func (h *host) handleValue(q Request, dst any) error {
	value, err := h.handle(q)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

// A paused scheduled project can still receive Main messages. Read it from
// a second client while an attached first client is waiting for its reply.
func TestLiveMainAcrossClients(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "local-fixture"}
	db, err := project.Create(root, "fixture", "auto")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	entered := make(chan agent.LocalTurn, 1)
	finish := make(chan struct{})
	r, err := rt.OpenPaused(t.Context(), db, cfg, func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		turn.Emit("visible_delta", "partial")
		entered <- turn
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-finish:
			return "final", nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	app := autop.Wrap(r)
	h := host{ctx: t.Context(), root: root, projects: map[string]*resident{db.Info.ID: {app: app, info: db.Info}}}
	path := filepath.Join(root, "doc.txt")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := handle(t.Context(), app, Command{Op: "message", Files: []string{path}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case turn := <-entered:
		if !strings.Contains(turn.Message, "doc.txt") {
			t.Fatalf("attachment missing: %q", turn.Message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Main did not start")
	}
	if _, err = h.handle(Request{Action: "delete", Project: db.Info.ID}); err == nil {
		t.Fatal("deleted a project with a live client turn")
	}
	for range 32 {
		if _, err := r.Send("main", "backlog"); err != nil {
			t.Fatal(err)
		}
	}
	get := func(action string) any {
		t.Helper()
		v, err := h.handle(Request{Project: db.Info.ID, Action: action, Command: Command{Session: "main"}})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	live := get("preview").(HistoryEntry)
	if live.ID != id || live.StartedMS == 0 || live.Position != 3 || live.Text != "partial" {
		t.Fatalf("unexpected preview: %+v", live)
	}
	rows := get("history").([]HistoryEntry)
	if len(rows) < 2 || rows[0].StartedMS != live.StartedMS || rows[len(rows)-1] != live {
		t.Fatalf("missing running turn or preview: %+v", rows)
	}
	close(finish)
	deadline := time.Now().Add(5 * time.Second)
	for get("preview").(HistoryEntry).ID != 0 {
		if time.Now().After(deadline) {
			t.Fatal("preview persisted past completion")
		}
		time.Sleep(5 * time.Millisecond)
	}
	var result string
	if err = db.DB.QueryRow("SELECT result FROM turns WHERE id=?", id).Scan(&result); err != nil || result != "final" {
		t.Fatalf("unexpected persisted reply: %q %v", result, err)
	}
}
